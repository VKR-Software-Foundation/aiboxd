package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
)

// TestTearDownIsTheSharedFlushKillDetachPrefix pins the ONE prefix that stop and
// the snapshot service both run before they decide the disk's fate.
//
// The distinction it pins is the one a caller acts on, and it is easy to collapse
// by accident:
//
//   - a failed Runtime.Stop is FATAL and wraps sandbox.ErrProcessSurvived, because the VMM
//     may still be writing: the caller must touch neither the disk nor the handle,
//     and the handle has to survive so the sweep can find the process;
//   - a failed Detach is NON-FATAL: the VMM is already dead, so the disk is still
//     the sandbox's state and the caller still preserves it.
//   - on success the handle is DROPPED and the ref cleared: a ref that outlived its
//     VMM would name a process that no longer exists.
//
// A snapshot capture that copied this logic instead of calling it would copy a
// disk a live VMM is writing the day the two drifted — the half-written snapshot
// the mechanism exists to prevent.
func TestTearDownIsTheSharedFlushKillDetachPrefix(t *testing.T) {
	t.Run("clean teardown drops the handle", func(t *testing.T) {
		f := newTearDownFixture(t)
		errs, fatal := f.stop.TearDown(context.Background(), f.sb)
		if fatal != nil {
			t.Fatalf("TearDown fatal = %v, want nil", fatal)
		}
		if len(errs) > 0 {
			t.Fatalf("TearDown errs = %v, want none", errs)
		}
		if f.sb.MachineRef() != 0 {
			t.Fatalf("machine ref = %v after a clean teardown, want cleared", f.sb.MachineRef())
		}
		if _, err := f.machines.Get(f.ref); !errors.Is(err, sandbox.ErrMachineNotFound) {
			t.Fatalf("machines.Get after teardown = %v, want sandbox.ErrMachineNotFound", err)
		}
	})

	t.Run("a surviving VMM is fatal and keeps the handle", func(t *testing.T) {
		f := newTearDownFixture(t)
		f.runtime.stopErr = errors.New("kill: device or resource busy")
		_, fatal := f.stop.TearDown(context.Background(), f.sb)
		if !errors.Is(fatal, sandbox.ErrProcessSurvived) {
			t.Fatalf("TearDown fatal = %v, want sandbox.ErrProcessSurvived", fatal)
		}
		if f.sb.MachineRef() != f.ref {
			t.Fatalf("machine ref = %v after a surviving VMM, want %v kept", f.sb.MachineRef(), f.ref)
		}
	})

	t.Run("a failed detach is non-fatal", func(t *testing.T) {
		f := newTearDownFixture(t)
		f.network.detachErr = errors.New("netns: not found")
		errs, fatal := f.stop.TearDown(context.Background(), f.sb)
		if fatal != nil {
			t.Fatalf("TearDown fatal = %v from a detach failure, want nil: the VMM is dead", fatal)
		}
		if len(errs) == 0 {
			t.Fatal("TearDown reported no error for a failed detach; the caller could not retry it")
		}
	})
}

// tearDownFixture is the minimum a teardown needs: a sandbox in Stopping with a
// resolved machine handle, and the three ports the prefix calls.
type tearDownFixture struct {
	sb       *sandbox.Sandbox
	machines *sandbox.Machines
	ref      sandbox.MachineRef
	runtime  *tdRuntime
	network  *tdNetwork
	stop     *sandbox.StopSandbox
}

const tdRef = sandbox.MachineRef(4321)

func newTearDownFixture(t *testing.T) *tearDownFixture {
	t.Helper()
	sb := newTestSandbox(t)
	moveTo(t, sb, sandbox.StateReady)
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID: "netns-sb-1",
		TAP:       "tap-sb-1",
		IP:        "10.0.0.2",
		PrefixLen: 24,
		MAC:       "02:00:00:00:00:02",
	})
	if err != nil {
		t.Fatalf("NewAttachment: %v", err)
	}
	if err := sb.Attach(att); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	// The ref is recorded while the sandbox is still Ready: that is the BOOT
	// half of the machine lifecycle, and it is the only state the boot's record
	// is legal in. Moving to Stopping first would make the fixture itself the
	// wiring fault under test.
	if err := sb.SetMachineRef(tdRef); err != nil {
		t.Fatalf("SetMachineRef: %v", err)
	}
	if err := sb.Advance(sandbox.StateStopping); err != nil {
		t.Fatalf("advance to Stopping: %v", err)
	}

	f := &tearDownFixture{
		sb:      sb,
		ref:     tdRef,
		runtime: &tdRuntime{},
		network: &tdNetwork{},
	}
	f.machines = sandbox.NewMachines()
	f.machines.Put(&tdMachine{ref: tdRef})

	deps := sandbox.Deps{
		Runtime:    f.runtime,
		Network:    f.network,
		GuestAgent: &tdAgent{},
		Artifacts:  &tdArtifacts{},
		IDs:        &tdIDs{},
		Machines:   f.machines,
		Sandboxes:  sandbox.NewRepo(),
		Locks:      sandbox.NewLocks(),
	}
	f.stop = sandbox.NewStopSandbox(deps, sandbox.NewRepo())
	return f
}

type tdMachine struct{ ref sandbox.MachineRef }

func (m *tdMachine) Ref() sandbox.MachineRef          { return m.ref }
func (m *tdMachine) ConsoleLogs() []string            { return nil }
func (m *tdMachine) VsockPath() string                { return "" }
func (m *tdMachine) GuestNetwork() sandbox.Attachment { return sandbox.Attachment{} }

type tdRuntime struct{ stopErr error }

func (r *tdRuntime) Boot(context.Context, sandbox.BootSpec) (sandbox.Machine, error) {
	return nil, errors.New("not used")
}
func (r *tdRuntime) Stop(context.Context, sandbox.Machine) error { return r.stopErr }

type tdNetwork struct{ detachErr error }

func (n *tdNetwork) Attach(context.Context, string) (sandbox.Attachment, error) {
	return sandbox.Attachment{}, errors.New("not used")
}
func (n *tdNetwork) Carrier(context.Context, sandbox.Attachment) error { return nil }
func (n *tdNetwork) Egress(_ context.Context, a sandbox.Attachment) (sandbox.Attachment, error) {
	return a, nil
}
func (n *tdNetwork) Detach(context.Context, sandbox.Attachment) error { return n.detachErr }

type tdAgent struct{}

func (tdAgent) WaitReady(context.Context, sandbox.Machine) error                    { return nil }
func (tdAgent) Provision(context.Context, sandbox.Machine, sandbox.GuestSpec) error { return nil }
func (tdAgent) Resume(context.Context, sandbox.Machine, sandbox.GuestSpec) error    { return nil }
func (tdAgent) Sync(context.Context, sandbox.Machine) error                         { return nil }

type tdArtifacts struct{}

func (tdArtifacts) Materialize(context.Context, image.ImageRef) (sandbox.Artifact, error) {
	return sandbox.Artifact{}, nil
}
func (tdArtifacts) Writable(_ context.Context, a sandbox.Artifact, _ string) (sandbox.Artifact, error) {
	return a, nil
}
func (tdArtifacts) Preserve(context.Context, string) (int64, error) { return 0, nil }
func (tdArtifacts) Reopen(_ context.Context, a sandbox.Artifact, _ string) (sandbox.Artifact, error) {
	return a, nil
}
func (tdArtifacts) ClonePreserved(_ context.Context, a sandbox.Artifact, _, _ string) (sandbox.Artifact, error) {
	return a, nil
}
func (tdArtifacts) DiscardWritable(context.Context, string) error { return nil }
func (tdArtifacts) SweepTransient(context.Context, []string, []string) (int, error) {
	return 0, nil
}
func (tdArtifacts) Discard(context.Context, string) error         { return nil }
func (tdArtifacts) Purge(context.Context, string) error           { return nil }
func (tdArtifacts) Release(context.Context, image.ImageRef) error { return nil }

type tdIDs struct{}

func (tdIDs) NewID() string         { return "sb-1" }
func (tdIDs) NewSnapshotID() string { return "snap-1" }
