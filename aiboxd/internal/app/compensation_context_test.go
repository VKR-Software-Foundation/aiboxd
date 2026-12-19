package app

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/adapters/fake"
	"aiboxd/internal/domain"
)

// Teardown is decided on what actually happened on the host, not on whether the
// client that asked for it is still connected. These tests drive a request
// context that is already cancelled into every teardown and compensation path
// and assert that the side effects still run, and that a handle or a disk whose
// VM might still be alive is never dropped or removed.

// TestStopCancelledRequestContextStillPreserves: a client that hangs up during a
// stop must not make the stop's own work fail. The preserved disk is the only
// resumable state there is.
//
// The lock is taken first (Locks.Acquire is context-aware on purpose, so a client
// can abandon a WAIT), and the client goes away AFTER it: the request is
// cancelled from inside the stop, by the network's Detach. That is the window a
// teardown must survive — the remaining steps, Preserve above all, run on
// teardown(ctx) and not on the request.
func TestStopCancelledRequestContextStillPreserves(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	netw := &fake.CancellingNetwork{Network: h.network, OnCall: "network.Detach"}
	d := h.deps()
	d.Network = netw
	h.network.FailDetach(errors.New("netns busy")) // the detach failure the cancel is attached to

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	netw.Arm(cancel)

	err := NewStopSandbox(d, repoWith(sb)).StopSandbox(ctx, sb.ID())
	if !netw.Fired() {
		t.Fatal("the test never cancelled the request mid-stop: the assertion would be vacuous")
	}
	if err == nil {
		t.Fatal("StopSandbox = nil, want the detach failure it was armed with")
	}
	// The cancellation did not turn into a second, teardown-wide failure: the
	// disk is still preserved, and nothing was discarded.
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v) on a cancelled stop: the preserved disk is the only resumable state", got)
	}
	if got := h.artifacts.Preserved(); len(got) != 1 || got[0] != sb.ID() {
		t.Fatalf("Preserve(%v), want [%s]: the teardown inherited the request's cancellation", got, sb.ID())
	}
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved() = false after a cancelled request")
	}
}

// TestSnapshotCancelledRequestContextStillCaptures: the capture copies the
// preserved disk. A client that hangs up mid-capture must not abandon it and
// leave the sandbox Snapshotting with the disk neither captured nor settled.
//
// Same trigger as the stop's: the request is cancelled from inside the snapshot,
// by the network's Detach, and the capture steps that follow run on teardown(ctx).
func TestSnapshotCancelledRequestContextStillCaptures(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	netw := &fake.CancellingNetwork{Network: h.network, OnCall: "network.Detach"}
	d := h.deps()
	d.Network = netw
	uc := NewSnapshotService(d, repoWith(sb))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	netw.Arm(cancel)

	res, err := uc.SnapshotSession(ctx, snapshotCommand(sb.CurrentSessionID()))
	if !netw.Fired() {
		t.Fatal("the test never cancelled the request mid-capture: the assertion would be vacuous")
	}
	if err != nil {
		t.Fatalf("SnapshotSession = %v, want the capture to complete on teardown(ctx)", err)
	}
	if res.Snapshot.ID == "" {
		t.Fatal("no snapshot was captured")
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v) on a cancelled snapshot", got)
	}
	if sb.State() != domain.StateStopped {
		t.Fatalf("state = %v, want Stopped", sb.State())
	}
}

// TestCreateCompensationIgnoresACancelledRequestContext: a create whose client
// went away still has a live VMM, netns and disk to unwind. If the compensation
// inherits the cancelled request, every one of those steps fails and the
// sandbox leaks for the life of the host.
func TestCreateCompensationIgnoresACancelledRequestContext(t *testing.T) {
	h := newHarness()
	// The client hangs up as the boot's last network step completes — before the
	// guest is asked whether it is ready — which is the disconnect the
	// compensation must outlive.
	netw := &fake.CancellingNetwork{Network: h.network, OnCall: "network.Carrier"}
	d := h.deps()
	d.Network = netw
	uc := NewCreateSandbox(d)
	h.agent.FailReady(errors.New("guest never became ready"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	netw.Arm(cancel)

	if _, err := uc.CreateSandbox(ctx, validCreateCommand()); err == nil {
		t.Fatal("CreateSandbox = nil, want the boot failure")
	}
	if !netw.Fired() {
		t.Fatal("the test never cancelled the request context: the assertion would be vacuous")
	}
	if got := h.network.Detached(); len(got) != 1 {
		t.Fatalf("network.Detach called %d times after a cancelled create, want 1: the netns leaked", len(got))
	}
	if n := len(h.runtime.Stops()); n != 1 {
		t.Fatalf("runtime.Stop called %d times, want 1: the VMM leaked", n)
	}
	if got := h.artifacts.Discarded(); len(got) != 1 {
		t.Fatalf("artifact.Discard(%v), want one: the per-sandbox disk leaked", got)
	}
	if n := h.locks.len(); n != 0 {
		t.Fatalf("the lock table holds %d entries after a cancelled create", n)
	}
}

// TestCreateFailedCompensationKeepsTheMachineHandle: a Runtime.Stop that fails
// means the VMM may still be writing its disk. Dropping the handle would lose
// the only thing that can stop it, and discarding the disk would unlink it from
// under a live process.
func TestCreateFailedCompensationKeepsTheMachineHandle(t *testing.T) {
	h := newHarness()
	h.runtime.FailStop(errors.New("vm refused to die"))
	h.agent.FailReady(errors.New("agent never became ready"))

	sb, err := h.uc.CreateSandbox(context.Background(), validCreateCommand())
	if err == nil {
		t.Fatal("CreateSandbox = nil, want the failure")
	}
	if !errors.Is(err, ErrProcessSurvived) {
		t.Fatalf("err = %v, want ErrProcessSurvived: the stop could not confirm the VMM exited", err)
	}
	ref := sb.MachineRef()
	if ref == 0 {
		t.Fatal("the sandbox lost its machine ref")
	}
	if _, gerr := h.deps().Machines.Get(ref); gerr != nil {
		t.Fatalf("machine %v dropped after a failed stop: %v", ref, gerr)
	}
	touched := append(append([]string{}, h.artifacts.Discarded()...), h.artifacts.DiscardedWritables()...)
	if len(touched) != 0 {
		t.Fatalf("the writable was removed after a failed stop: %v", touched)
	}
	// The network is still unwound: a failing Stop must not skip the detach.
	if n := len(h.network.Detached()); n != 1 {
		t.Fatalf("network.Detach called %d times, want 1", n)
	}
}

// TestResumeFailedCompensationKeepsTheMachineHandle: resume's failBoot must obey
// the same rule — a VMM that would not stop keeps its handle and the clone it
// may still be writing stays on disk.
func TestResumeFailedCompensationKeepsTheMachineHandle(t *testing.T) {
	h := newHarness()
	sb, repo := h.stoppedSandbox(t)
	h.runtime.FailStop(errors.New("vm refused to die"))
	h.agent.FailResume(errors.New("provision exploded"))

	_, err := h.newResumer(repo).ResumeSandbox(context.Background(), resumeCommand(sb))
	if err == nil {
		t.Fatal("ResumeSandbox = nil, want the failure")
	}
	if !errors.Is(err, ErrProcessSurvived) {
		t.Fatalf("err = %v, want ErrProcessSurvived", err)
	}
	ref := sb.MachineRef()
	if ref == 0 {
		t.Fatal("the sandbox lost its machine ref")
	}
	if _, gerr := h.deps().Machines.Get(ref); gerr != nil {
		t.Fatalf("machine %v dropped after a failed stop: %v", ref, gerr)
	}
	if got := h.artifacts.DiscardedWritables(); len(got) != 0 {
		t.Fatalf("DiscardWritable(%v) after a failed stop: the clone may still be written", got)
	}
}

// TestResumeCompensationIgnoresACancelledRequestContext: same rule for the
// pre-boot half. The request is cancelled from inside the resume — by the
// network's Attach — so the compensation that follows must run on teardown(ctx)
// and still remove the clone it created.
func TestResumeCompensationIgnoresACancelledRequestContext(t *testing.T) {
	h := newHarness()
	sb, repo := h.stoppedSandbox(t)
	netw := &fake.CancellingNetwork{Network: h.network, OnCall: "network.Attach"}
	d := h.deps()
	d.Network = netw
	uc := NewResumeSandbox(d, repo)
	boom := errors.New("agent attach exploded")
	h.agent.FailResume(boom)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	netw.Arm(cancel)

	_, err := uc.ResumeSandbox(ctx, resumeCommand(sb))
	if !netw.Fired() {
		t.Fatal("the test never cancelled the request mid-resume: the assertion would be vacuous")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the cause %v", err, boom)
	}
	if got := h.artifacts.DiscardedWritables(); len(got) != 1 {
		t.Fatalf("DiscardWritable(%v), want one attempt that the request did not cancel", got)
	}
	if sb.State() != domain.StateStopped {
		t.Fatalf("state = %v, want Stopped: a clean compensation is retryable", sb.State())
	}
}

// TestDetachKeepsTheAttachmentWhenItFails: a Detach that fails leaves the netns
// and TAP in place, so the aggregate must keep their names — otherwise a
// retried stop cannot detach what is still there.
func TestDetachKeepsTheAttachmentWhenItFails(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	sb.SetMachineRef(0)
	h.network.FailDetach(errors.New("netns busy"))

	if err := NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err == nil {
		t.Fatal("StopSandbox = nil, want the failure")
	}
	att := sb.Attachment()
	if att == nil || att.NetworkID == "" {
		t.Fatal("the attachment was cleared although Detach failed: a retry cannot name the netns")
	}

	// The retry — with the network available this time — can still detach by
	// name. A Failed sandbox cannot be stopped a second time, so the retry is the
	// resume path's compensation, which takes the aggregate's attachment exactly
	// as the caller passes it in.
	h.network.FailDetach(nil)
	att2 := *att
	u := NewResumeSandbox(h.deps(), NewRepo())
	if err := u.failBoot(context.Background(), sb, &att2, nil, errors.New("retry")); err == nil {
		t.Fatal("failBoot = nil, want the retry's cause")
	}
	detached := h.network.Detached()
	if len(detached) != 2 || detached[1].NetworkID != att.NetworkID {
		t.Fatalf("retried detach = %+v, want it to name %q again", detached, att.NetworkID)
	}
}

// TestSnapshotDetachSuccessClearsTheAttachment: a capture that detached the
// network must not leave the stopped sandbox naming a namespace that is gone.
func TestSnapshotDetachSuccessClearsTheAttachment(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	uc := h.newSnapshotter(repoWith(sb))

	if _, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID())); err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}
	if att := sb.Attachment(); att != nil && att.NetworkID != "" {
		t.Fatalf("a stopped sandbox still names netns %q, which the detach destroyed", att.NetworkID)
	}
}

// TestSnapshotDetachFailureKeepsTheAttachment: the failed half of the same rule.
func TestSnapshotDetachFailureKeepsTheAttachment(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	h.network.FailDetach(errors.New("netns busy"))
	uc := h.newSnapshotter(repoWith(sb))

	if _, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID())); err == nil {
		t.Fatal("SnapshotSession = nil, want the detach failure")
	}
	if att := sb.Attachment(); att == nil || att.NetworkID == "" {
		t.Fatal("the attachment was cleared although the detach failed")
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v) after a detach failure: the VMM is dead and the disk is resumable", got)
	}
}
