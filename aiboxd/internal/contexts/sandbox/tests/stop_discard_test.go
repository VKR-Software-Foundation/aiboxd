package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/contexts/sandbox"
)

// The per-sandbox writable's cleanup rules, rewritten for snapshot/resume.
//
// Discard used to be what stop did to the clone. It is not any more: a Ready stop
// PRESERVES the clone so the sandbox can be resumed, and Discard is now the
// Booting cleanup and the failure cleanup — and never the cleanup of a disk a VMM
// may still hold.

// TestStopFromReadyPreservesInsteadOfDiscarding is the reversal, stated as one
// assertion pair so a reader who remembers the old test finds the change.
func TestStopFromReadyPreservesInsteadOfDiscarding(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)

	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("sandbox.StopSandbox: %v", err)
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v) on a Ready stop; the clone must be preserved, not removed", got)
	}
	if got := h.artifacts.Preserved(); len(got) != 1 || got[0] != sb.ID() {
		t.Fatalf("Preserve(%v), want [%s]", got, sb.ID())
	}
}

// TestStopFromBootingDiscardsWhatItBuilt: a non-resumable stop is the one case
// where the clone is removed, because nothing consistent exists to keep.
func TestStopFromBootingDiscardsWhatItBuilt(t *testing.T) {
	h := newSupport()
	sb, repo := h.stopInState(t, sandbox.StateBooting)
	h.bootInto(t, sb)
	h.rec.Reset()

	if err := sandbox.NewStopSandbox(h.deps(), repo).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("sandbox.StopSandbox: %v", err)
	}
	if got := h.artifacts.Discarded(); len(got) != 1 || got[0] != sb.ID() {
		t.Fatalf("Discard(%v), want [%s]", got, sb.ID())
	}

	// After the VM: the disk is still in use until the machine is gone.
	calls := h.calls()
	index := func(label string) int { return indexOf(calls, label) }
	stop, discard := index("runtime.Stop"), index("artifact.Discard")
	if stop < 0 || discard < 0 || !(stop < discard) {
		t.Fatalf("artifact.Discard at %d, runtime.Stop at %d: the clone must outlive the machine (%v)",
			discard, stop, calls)
	}
}

// TestStopRuntimeFailureLeavesTheDiskForTheSweep: a VMM that will not die must not
// have its disk removed — it may still be writing it — so the file is left for
// the startup sweep, and the error says which sandbox leaked it.
func TestStopRuntimeFailureLeavesTheDiskForTheSweep(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	h.runtime.FailStop(errors.New("vm refused to die"))

	err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID())
	if err == nil {
		t.Fatal("sandbox.StopSandbox with a refusing runtime = nil error, want the failure surfaced")
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v) after a failed runtime stop: the VMM may still hold the disk", got)
	}
	if got := h.artifacts.Preserved(); len(got) != 0 {
		t.Fatalf("Preserve(%v) after a failed runtime stop, want none", got)
	}
	if !errors.Is(err, sandbox.ErrProcessSurvived) {
		t.Fatalf("err = %v, want sandbox.ErrProcessSurvived naming the surviving process", err)
	}
}

// TestStopDetachFailurePreservesTheDiskTheVMMNoLongerHolds: with the VM dead the
// disk is the sandbox's state and still resumable, so a detach that failed
// preserves it and marks the aggregate Failed — a teardown that failed on the
// network is a reason to retry, not a reason to delete the data.
func TestStopDetachFailurePreservesTheDiskTheVMMNoLongerHolds(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	h.network.FailDetach(errors.New("netns busy"))

	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err == nil {
		t.Fatal("sandbox.StopSandbox = nil, want the detach failure")
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v) after a detach failure: the VMM is dead and the disk is resumable", got)
	}
	if got := h.artifacts.Preserved(); len(got) != 1 || got[0] != sb.ID() {
		t.Fatalf("Preserve(%v), want [%s]", got, sb.ID())
	}
	if !sb.WritablePreserved() {
		t.Fatal("WritablePreserved() = false after a preserved disk")
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}
}

// TestStopLegalStates pins which states a stop accepts, now that Ready has real
// work: Pending is a typed refusal with no side effect, Stopped is the
// idempotent nil, Failed is the CLEANUP RETRY (a bare sandboxIn(Failed) has
// nothing left to clean, so it is also the idempotent nil), and
// Stopping/Snapshotting are the two transient sentinels.
func TestStopLegalStates(t *testing.T) {
	tests := []struct {
		from      sandbox.State
		wantErr   error
		wantState sandbox.State
	}{
		{sandbox.StatePending, sandbox.ErrInvalidTransition, sandbox.StatePending},
		{sandbox.StateFailed, nil, sandbox.StateFailed},
		{sandbox.StateStopped, nil, sandbox.StateStopped},
		{sandbox.StateStopping, sandbox.ErrSandboxStopping, sandbox.StateStopping},
		{sandbox.StateSnapshotting, sandbox.ErrSandboxSnapshotting, sandbox.StateSnapshotting},
	}
	for _, tt := range tests {
		t.Run(tt.from.String(), func(t *testing.T) {
			h := newSupport()
			sb := sandboxIn(t, tt.from)
			h.rec.Reset()

			err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID())
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("sandbox.StopSandbox from %v = %v, want nil", tt.from, err)
				}
			} else if !errors.Is(err, tt.wantErr) {
				t.Fatalf("sandbox.StopSandbox from %v = %v, want %v", tt.from, err, tt.wantErr)
			}
			if sb.State() != tt.wantState {
				t.Fatalf("state = %v, want %v", sb.State(), tt.wantState)
			}
			if tt.wantErr != nil && tt.from != sandbox.StateStopping && tt.from != sandbox.StateSnapshotting {
				if got := h.calls(); len(got) != 0 {
					t.Fatalf("side effects from a refused stop: %v", got)
				}
			}
		})
	}
}

// TestStopDoesNotPreserveAFailedState is a second, narrower guard on the failure
// rule for a failed Runtime.Stop: the writable is neither renamed
// nor removed, so the sweep — and only the sweep — collects it once no VMM holds
// it.
func TestStopDoesNotPreserveAFailedState(t *testing.T) {
	h := newSupport()
	sb := h.readySandbox(t)
	h.runtime.FailStop(errors.New("vm refused to die"))
	if err := sandbox.NewStopSandbox(h.deps(), repoWith(sb)).StopSandbox(context.Background(), sb.ID()); err == nil {
		t.Fatal("sandbox.StopSandbox = nil, want the runtime failure")
	}
	touched := append(append([]string{}, h.artifacts.Preserved()...), h.artifacts.Discarded()...)
	touched = append(touched, h.artifacts.DiscardedWritables()...)
	if len(touched) != 0 {
		t.Fatalf("the writable was touched after a failed runtime stop: %v", touched)
	}
}
