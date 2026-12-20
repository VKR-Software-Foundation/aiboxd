package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/contexts/sandbox"
)

// Failed is terminal for RESUME, not for CLEANUP.
//
// A stop that could not finish its teardown settles the sandbox Failed: the VMM
// may survive, the netns may survive, the preserved disk may be half-renamed. Every
// one of those is a HOST-side leftover, and a Failed sandbox that refuses every
// subsequent stop leaves it there until the next restart sweeps it — with a TAP and
// a netns leaked in the meantime. So a stop of a Failed sandbox is a CLEANUP RETRY:
// it runs the same teardown, clears only what it actually finished, and is
// idempotent the moment everything is gone. The state stays Failed, so resume keeps
// refusing it with the terminal 409.

// failSandbox drives a Ready sandbox into Failed through a real failed stop, so the
// test starts from the aggregate a production failure produces rather than a state
// hand-assembled in the test.
func (h *support) failSandbox(t *testing.T) *sandbox.Sandbox {
	t.Helper()
	sb := h.readySandbox(t)
	h.network.FailDetach(errors.New("netlink busy"))
	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err == nil {
		t.Fatal("setup: the stop succeeded, so the detach failure was not exercised")
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("setup: state = %v, want Failed", sb.State())
	}
	if sb.Attachment() == nil {
		t.Fatal("setup: the failed detach cleared the attachment it did not remove")
	}
	return sb
}

// TestStopOfAFailedSandboxRetriesTheDetach: the first stop failed on the detach and
// left the netns in place. The second stop is a retry, not a refusal: it detaches,
// clears the attachment, and reports success with the sandbox still Failed.
func TestStopOfAFailedSandboxRetriesTheDetach(t *testing.T) {
	h := newSupport()
	sb := h.failSandbox(t)
	h.network.FailDetach(nil) // the transient cause is gone

	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("sandbox.StopSandbox on a Failed sandbox = %v; a teardown retry must be allowed", err)
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed: cleanup does not make the sandbox resumable", sb.State())
	}
	if att := sb.Attachment(); att != nil && (att.NetworkID() != "" || att.TAP() != "") {
		t.Fatalf("attachment still names a live namespace/TAP %+v after a successful retry", att)
	}
	if got := h.network.Detached(); len(got) == 0 {
		t.Fatal("the retry did not detach the network")
	}
}

// TestStopOfAFailedSandboxIsIdempotentOnceClean: a third stop finds nothing left to
// do and answers success — a cleanup verb that refuses its own repeat is a verb the
// client cannot use to confirm the host is clean.
func TestStopOfAFailedSandboxIsIdempotentOnceClean(t *testing.T) {
	h := newSupport()
	sb := h.failSandbox(t)
	h.network.FailDetach(nil)

	for i := 0; i < 3; i++ {
		if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err != nil {
			t.Fatalf("stop %d on a clean Failed sandbox: %v, want idempotent success", i, err)
		}
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}
}

// TestStopOfAFailedSandboxStopsASurvivingMachine: the reason Failed exists in this
// shape is sandbox.ErrProcessSurvived — the VMM would not die and its handle was kept so it
// could be stopped. A stop must USE that handle; refusing Failed is exactly how the
// surviving process outlives the daemon.
func TestStopOfAFailedSandboxStopsASurvivingMachine(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	repo := repoWith(sb)
	// The shape a failed stop leaves when the VMM would not die: Failed, the
	// handle still resident, and the disk untouched.
	h.runtime.FailStop(errors.New("vm refused to die"))
	if err := sandbox.NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), sb.ID()); !errors.Is(err, sandbox.ErrProcessSurvived) {
		t.Fatalf("setup: sandbox.StopSandbox = %v, want sandbox.ErrProcessSurvived", err)
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("setup: state = %v, want Failed", sb.State())
	}
	if _, err := h.machines.Get(sb.MachineRef()); err != nil {
		t.Fatalf("setup: the surviving handle was dropped: %v", err)
	}

	h.runtime.FailStop(nil) // the VM can now be killed
	before := len(h.runtime.Stops())

	if err := sandbox.NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("sandbox.StopSandbox on a Failed sandbox with a live handle = %v", err)
	}
	if got := len(h.runtime.Stops()); got == before {
		t.Fatal("Runtime.Stop was not called: the surviving VMM was not reached")
	}
	if _, err := h.machines.Get(sb.MachineRef()); !errors.Is(err, sandbox.ErrMachineNotFound) {
		t.Fatalf("the handle survived a successful stop: Get = %v", err)
	}
}

// TestStopOfAFailedSandboxKeepsRetryingOnAFurtherFailure: a retry that fails again
// reports the state-typed error and leaves the sandbox retryable — there is no
// "give up and refuse" step, because the leftover is physical.
func TestStopOfAFailedSandboxKeepsRetryingOnAFurtherFailure(t *testing.T) {
	h := newSupport()
	sb := h.failSandbox(t)
	boom := errors.New("still busy")
	h.network.FailDetach(boom)

	err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID())
	if !errors.Is(err, boom) {
		t.Fatalf("sandbox.StopSandbox = %v, want the detach failure %v", err, boom)
	}
	if sb.Attachment() == nil {
		t.Fatal("the failed retry cleared the attachment it did not remove")
	}

	h.network.FailDetach(nil)
	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("stop after the transient cleared: %v", err)
	}
}

// TestStopOfAFailedSandboxWithAFailedPreserveKeepsTheDiskRetryable: a Preserve
// failure is the other Failed shape. The disk is still there, so the retry must run
// Preserve again rather than discard what it could not rename.
func TestStopOfAFailedSandboxWithAFailedPreserveKeepsTheDiskRetryable(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	h.artifacts.PreserveErr = errors.New("rename refused")
	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err == nil {
		t.Fatal("setup: the preserve failure was not exercised")
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("setup: state = %v, want Failed", sb.State())
	}
	if len(h.artifacts.Discarded()) != 0 {
		t.Fatalf("a failed preserve discarded the disk: %v", h.artifacts.Discarded())
	}

	h.artifacts.PreserveErr = nil
	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("stop retrying the preserve: %v", err)
	}
	if !sb.WritablePreserved() {
		t.Fatal("the retry did not preserve the disk it left behind")
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}
}

// TestResumeOfAFailedSandboxIsStillRefused: cleanup does not resurrect. A Failed
// sandbox has no consistent disk to boot, so resume keeps the terminal 409.
func TestResumeOfAFailedSandboxIsStillRefused(t *testing.T) {
	h := newSupport()
	sb := h.failSandbox(t)

	_, err := sandbox.NewResumeSandbox(h.deps(), repoWith(sb)).ResumeSandbox(context.Background(), resumeCommand(sb))
	if !errors.Is(err, sandbox.ErrSandboxNotResumable) {
		t.Fatalf("sandbox.ResumeSandbox on Failed = %v, want sandbox.ErrSandboxNotResumable", err)
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}
}
