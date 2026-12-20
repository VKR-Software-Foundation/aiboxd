package tests

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"aiboxd/internal/contexts/sandbox"
)

func TestStopSandboxOrderAndState(t *testing.T) {
	tests := []struct {
		name      string
		inState   sandbox.State
		withPID   bool
		wantCalls []string
		wantState sandbox.State
	}{
		{
			// A Ready stop flushes the guest, kills the VM, detaches the netns
			// and PRESERVES the writable: the clone now outlives the stop so the
			// sandbox can be resumed.
			name:      "ready syncs, stops, detaches and preserves",
			inState:   sandbox.StateReady,
			wantCalls: []string{"agent.Sync", "runtime.Stop", "network.Detach", "artifact.Preserve"},
			wantState: sandbox.StateStopped,
		},
		{
			// A sandbox that never became Ready must still be stoppable: the
			// VM is booting and its netns exists. With no machine recorded
			// there is nothing for the runtime to stop, so only the detach
			// runs — and it must still run. Nothing is preserved (a never-ready
			// guest has no consistent disk), so the clone is discarded.
			name:      "booting without a machine detaches and discards",
			inState:   sandbox.StateBooting,
			wantCalls: []string{"network.Detach", "artifact.Discard"},
			wantState: sandbox.StateStopped,
		},
		{
			name:      "booting with a recorded machine stops then detaches and discards",
			inState:   sandbox.StateBooting,
			withPID:   true,
			wantCalls: []string{"runtime.Stop", "network.Detach", "artifact.Discard"},
			wantState: sandbox.StateStopped,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newSupport()
			sb := h.readySandbox(t)
			if tt.inState != sandbox.StateReady {
				sb = sandboxIn(t, tt.inState)
				att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
					NetworkID: "netns-" + sb.ID(),
					TAP:       "tap-" + sb.ID(),
					IP:        "10.0.0.2",
					PrefixLen: 30,
					MAC:       "aa:fc:00:00:00:01",
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := sb.Attach(att); err != nil {
					t.Fatal(err)
				}
			}
			if tt.withPID {
				// The fake only stops refs it handed out, so boot one first.
				m, err := h.runtime.Boot(context.Background(), sandbox.BootSpec{SandboxID: sb.ID()})
				if err != nil {
					t.Fatal(err)
				}
				sb.SetMachineRef(m.Ref())
				// Stop takes the HANDLE, not the ref, because the runtime must
				// reach the jail tree it staged. The handle therefore has to be
				// resident in sandbox.Deps.Machines, exactly as sandbox.CreateSandbox leaves it.
				h.machines.Put(m)
			}
			moveState(t, sb, tt.inState)
			h.rec.Reset()

			uc := sandbox.NewStopSandbox(h.deps(), repoWith(sb))
			if err := uc.StopSandbox(context.Background(), sb.ID()); err != nil {
				t.Fatalf("sandbox.StopSandbox: %v", err)
			}
			if got := h.calls(); !reflect.DeepEqual(got, tt.wantCalls) {
				t.Fatalf("call order:\n got %v\nwant %v", got, tt.wantCalls)
			}
			if sb.State() != tt.wantState {
				t.Fatalf("state = %v, want %v", sb.State(), tt.wantState)
			}
		})
	}
}

func TestStopSandboxPassesTheRecordedMachineAndAttachment(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	wantRef := sb.MachineRef()
	wantAtt := *sb.Attachment()
	h.rec.Reset()

	uc := sandbox.NewStopSandbox(h.deps(), repoWith(sb))
	if err := uc.StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatal(err)
	}
	stops := h.runtime.Stops()
	if len(stops) != 1 || stops[0] != wantRef {
		t.Fatalf("runtime.Stop received %v, want [%v]", stops, wantRef)
	}
	detached := h.network.Detached()
	if len(detached) != 1 || detached[0] != wantAtt {
		t.Fatalf("network.Detach received %+v, want [%+v]", detached, wantAtt)
	}
}

func TestStopSandboxIsIdempotent(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	uc := sandbox.NewStopSandbox(h.deps(), repoWith(sb))
	ctx := context.Background()

	if err := uc.StopSandbox(ctx, sb.ID()); err != nil {
		t.Fatalf("first stop: %v", err)
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped", sb.State())
	}
	h.rec.Reset()

	// A second stop of an already-stopped sandbox is a no-op that returns nil
	// and touches nothing.
	if err := uc.StopSandbox(ctx, sb.ID()); err != nil {
		t.Fatalf("second stop = %v, want nil", err)
	}
	if got := h.calls(); len(got) != 0 {
		t.Fatalf("second stop produced side effects: %v", got)
	}
	if sb.State() != sandbox.StateStopped {
		t.Fatalf("state = %v, want Stopped unchanged", sb.State())
	}

	// And a third, for good measure: idempotence must not be a one-shot.
	if err := uc.StopSandbox(ctx, sb.ID()); err != nil {
		t.Fatalf("third stop = %v, want nil", err)
	}
	if len(h.runtime.Stops()) != 1 {
		t.Fatalf("runtime stopped %d times, want exactly 1", len(h.runtime.Stops()))
	}
}

func TestStopSandboxRejectedFromInvalidStates(t *testing.T) {
	tests := []struct {
		name string
		from sandbox.State
	}{
		{name: "pending", from: sandbox.StatePending},
		{name: "stopped", from: sandbox.StateStopped},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newSupport()
			sb := sandboxIn(t, tt.from)
			h.rec.Reset()

			uc := sandbox.NewStopSandbox(h.deps(), repoWith(sb))
			err := uc.StopSandbox(context.Background(), sb.ID())
			// Stopped is the idempotent no-op (covered separately); from
			// Pending there is nothing legal to do. Failed is deliberately NOT
			// here: a stop of it is the teardown retry (stop_failed_cleanup_test.go).
			if tt.from == sandbox.StateStopped {
				if err != nil {
					t.Fatalf("stop of stopped sandbox = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("stop from %v = nil, want an error", tt.from)
			}
			if sb.State() != tt.from {
				t.Fatalf("state = %v, want %v unchanged", sb.State(), tt.from)
			}
			if got := h.calls(); len(got) != 0 {
				t.Fatalf("side effects from an illegal stop: %v", got)
			}
		})
	}
}

func TestStopSandboxUnknownSandbox(t *testing.T) {
	h := newSupport()
	uc := sandbox.NewStopSandbox(h.deps(), sandbox.NewRepo())
	err := uc.StopSandbox(context.Background(), "missing")
	if !errors.Is(err, sandbox.ErrSandboxNotFound) {
		t.Fatalf("err = %v, want sandbox.ErrSandboxNotFound", err)
	}
}

func TestStopSandboxRuntimeErrorStillDetaches(t *testing.T) {
	// If the VM will not die, the netns must still go: leaving it behind
	// leaks a namespace and a TAP, and the sandbox must not be advertised as
	// Stopped while its network is alive.
	h := newSupport()
	sb := h.readySandbox(t)
	boom := errors.New("vm refused to die")
	h.runtime.FailStop(boom)
	h.rec.Reset()

	uc := sandbox.NewStopSandbox(h.deps(), repoWith(sb))
	err := uc.StopSandbox(context.Background(), sb.ID())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is(_, boom)", err)
	}
	if len(h.network.Detached()) != 1 {
		t.Fatalf("netns not detached after a failed stop; calls = %v", h.calls())
	}
	if sb.State() == sandbox.StateStopped {
		t.Fatal("sandbox reported Stopped although the runtime refused")
	}
}

func TestStopSandboxDropsTheMachineHandle(t *testing.T) {
	// A stopped sandbox can never be exec'd again, so the handle must not stay
	// resident in sandbox.Deps.Machines; only the success path reaches Stopped.
	h := newSupport()
	sb := h.readySandbox(t)
	ref := sb.MachineRef()
	if _, err := h.deps().Machines.Get(ref); err != nil {
		t.Fatalf("test setup: machine %v not resident before stop: %v", ref, err)
	}

	uc := sandbox.NewStopSandbox(h.deps(), repoWith(sb))
	if err := uc.StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.deps().Machines.Get(ref); err == nil {
		t.Fatalf("machine %v is still resident in sandbox.Deps.Machines after Stop", ref)
	}
}

func TestStopSandboxDetachErrorIsReturned(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	boom := errors.New("netns busy")
	h.network.FailDetach(boom)

	uc := sandbox.NewStopSandbox(h.deps(), repoWith(sb))
	err := uc.StopSandbox(context.Background(), sb.ID())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is(_, boom)", err)
	}
}
