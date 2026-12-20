package tests

import (
	"errors"
	"testing"
	"time"

	"aiboxd/internal/contexts/sandbox"
)

// The resume's first step CLAIMS the next boot generation. Claiming it is only
// half of a resume: a sandbox still parked in Stopped can be claimed a second
// time by any concurrent caller, and two boots then share one epoch — the wire
// session id stops naming exactly one boot. So the claim and the move into
// Booting happen in ONE critical section.

// TestNewSessionTransitionsToBooting: the claim is a transition, not a counter
// bump. After it the sandbox is Booting, which is what makes a second claim
// illegal and a resume the only way forward.
func TestNewSessionTransitionsToBooting(t *testing.T) {
	sb, _ := resumeReady(t)
	before := sb.CurrentSessionEpoch()

	if err := sb.NewSession(); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if sb.State() != sandbox.StateBooting {
		t.Fatalf("state after NewSession = %v, want Booting: the claim must carry the move", sb.State())
	}
	if got := sb.CurrentSessionEpoch(); got != before+1 {
		t.Fatalf("epoch = %d, want %d", got, before+1)
	}

	// A SECOND claim is refused: the sandbox left Stopped with the first one, so
	// two callers cannot claim one boot.
	if err := sb.NewSession(); !errors.Is(err, sandbox.ErrInvalidTransition) {
		t.Fatalf("second NewSession = %v, want ErrInvalidTransition", err)
	}
	if got := sb.CurrentSessionEpoch(); got != before+1 {
		t.Fatalf("epoch after a refused claim = %d, want %d unchanged", got, before+1)
	}
	if sb.State() != sandbox.StateBooting {
		t.Fatalf("state after a refused claim = %v, want Booting untouched", sb.State())
	}
}

// TestNewSessionDoubleClaimFromTwoCallers drives the same rule through two
// independent callers: exactly one may claim the boot, and the sandbox is Booting
// either way — never Stopped-with-a-claimed-epoch, which the next stop would tear
// down as if it were still parked.
func TestNewSessionDoubleClaimFromTwoCallers(t *testing.T) {
	sb, _ := resumeReady(t)
	before := sb.CurrentSessionEpoch()

	start := make(chan struct{})
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			results <- sb.NewSession()
		}()
	}
	close(start)

	ok := 0
	for i := 0; i < 2; i++ {
		if err := <-results; err == nil {
			ok++
		} else if !errors.Is(err, sandbox.ErrInvalidTransition) {
			t.Fatalf("loser's claim = %v, want ErrInvalidTransition", err)
		}
	}
	if ok != 1 {
		t.Fatalf("%d callers claimed the boot, want exactly 1", ok)
	}
	if got := sb.CurrentSessionEpoch(); got != before+1 {
		t.Fatalf("epoch = %d, want %d: one claim, one generation", got, before+1)
	}
	if sb.State() != sandbox.StateBooting {
		t.Fatalf("state = %v, want Booting", sb.State())
	}
}

// TestNewSessionFromNonStoppedStates: the claim is only legal from Stopped, and a
// refusal leaves both the epoch and the state alone.
func TestNewSessionFromNonStoppedStates(t *testing.T) {
	for _, from := range []sandbox.State{sandbox.StatePending, sandbox.StateBooting, sandbox.StateReady, sandbox.StateStopping, sandbox.StateSnapshotting, sandbox.StateFailed} {
		t.Run(from.String(), func(t *testing.T) {
			sb := newTestSandbox(t)
			moveTo(t, sb, from)
			before := sb.CurrentSessionEpoch()

			if err := sb.NewSession(); !errors.Is(err, sandbox.ErrInvalidTransition) {
				t.Fatalf("NewSession from %v = %v, want ErrInvalidTransition", from, err)
			}
			if sb.State() != from {
				t.Fatalf("state = %v, want %v unchanged", sb.State(), from)
			}
			if got := sb.CurrentSessionEpoch(); got != before {
				t.Fatalf("epoch = %d after a refused claim, want %d", got, before)
			}
		})
	}
}

// --- state-gated bookkeeping -------------------------------------------------

// The bookkeeping setters describe a sandbox in a particular phase of its life.
// Called in any other phase they silently produce an aggregate that contradicts
// itself: a Running sandbox carrying a preserved disk, a Pending one naming a
// snapshot no stop ever captured. Each setter therefore refuses a state its fact
// cannot describe, and a refusal applies NOTHING.

// TestSetWritablePreservedIsLegalOnlyWhereTheDiskCanBeParked: the preserved flag
// describes what a teardown did to the writable. A sandbox that never booted has
// no writable to keep, and a Ready one is still writing it.
func TestSetWritablePreservedIsLegalOnlyWhereTheDiskCanBeParked(t *testing.T) {
	legal := map[sandbox.State]bool{sandbox.StateStopping: true, sandbox.StateSnapshotting: true, sandbox.StateStopped: true, sandbox.StateFailed: true}
	for _, from := range allStates() {
		t.Run(from.String(), func(t *testing.T) {
			sb := newTestSandbox(t)
			moveTo(t, sb, from)

			err := sb.SetWritablePreserved(true)
			if legal[from] {
				if err != nil {
					t.Fatalf("SetWritablePreserved from %v = %v, want nil", from, err)
				}
				if !sb.WritablePreserved() {
					t.Fatal("WritablePreserved = false after a legal set")
				}
				return
			}
			if !errors.Is(err, sandbox.ErrInvalidTransition) {
				t.Fatalf("SetWritablePreserved from %v = %v, want ErrInvalidTransition", from, err)
			}
			if sb.WritablePreserved() {
				t.Fatalf("WritablePreserved = true after a refused set from %v", from)
			}
		})
	}
}

// TestSetStopReasonIsLegalOnlyWhereAStopCanEnd: a stop reason describes a stop.
// Pending and Booting never stopped, and Ready is running.
func TestSetStopReasonIsLegalOnlyWhereAStopCanEnd(t *testing.T) {
	legal := map[sandbox.State]bool{sandbox.StateStopping: true, sandbox.StateSnapshotting: true, sandbox.StateStopped: true, sandbox.StateFailed: true}
	for _, from := range allStates() {
		t.Run(from.String(), func(t *testing.T) {
			sb := newTestSandbox(t)
			moveTo(t, sb, from)

			err := sb.SetStopReason(sandbox.StopReasonSnapshot)
			if legal[from] {
				if err != nil {
					t.Fatalf("SetStopReason from %v = %v, want nil", from, err)
				}
				if got := sb.StopReason(); got != sandbox.StopReasonSnapshot {
					t.Fatalf("StopReason = %q, want %q", got, sandbox.StopReasonSnapshot)
				}
				return
			}
			if !errors.Is(err, sandbox.ErrInvalidTransition) {
				t.Fatalf("SetStopReason from %v = %v, want ErrInvalidTransition", from, err)
			}
			if got := sb.StopReason(); got != "" {
				t.Fatalf("StopReason = %q after a refused set from %v", got, from)
			}
		})
	}
}

// TestSnapshotReferenceSettersAreLegalOnlyWhereASnapshotCanExist: recording the
// snapshot a sandbox boots from (and its capture time) describes a sandbox that
// HAS booted. A Pending or Booting sandbox has no boot that could have produced
// one; a Ready sandbox legitimately carries the source it was created from, which
// is what create-from-snapshot records AFTER its boot.
func TestSnapshotReferenceSettersAreLegalOnlyWhereASnapshotCanExist(t *testing.T) {
	legal := map[sandbox.State]bool{sandbox.StateReady: true, sandbox.StateStopping: true, sandbox.StateStopped: true, sandbox.StateFailed: true}
	at := time.Unix(1700000000, 0).UTC()
	for _, from := range allStates() {
		t.Run(from.String(), func(t *testing.T) {
			sb := newTestSandbox(t)
			moveTo(t, sb, from)

			err := sb.SetCurrentSnapshot("snap-1")
			var setAtErr error
			if legal[from] {
				if err != nil {
					t.Fatalf("SetCurrentSnapshot from %v = %v, want nil", from, err)
				}
				setAtErr = sb.SetSnapshottedAt(at)
				if setAtErr != nil {
					t.Fatalf("SetSnapshottedAt from %v = %v, want nil", from, setAtErr)
				}
				if got := sb.CurrentSnapshotID(); got != "snap-1" {
					t.Fatalf("CurrentSnapshotID = %q, want snap-1", got)
				}
				if got := sb.SnapshottedAt(); !got.Equal(at) {
					t.Fatalf("SnapshottedAt = %v, want %v", got, at)
				}
				return
			}
			if !errors.Is(err, sandbox.ErrInvalidTransition) {
				t.Fatalf("SetCurrentSnapshot from %v = %v, want ErrInvalidTransition", from, err)
			}
			if setAtErr := sb.SetSnapshottedAt(at); !errors.Is(setAtErr, sandbox.ErrInvalidTransition) {
				t.Fatalf("SetSnapshottedAt from %v = %v, want ErrInvalidTransition", from, setAtErr)
			}
			if got := sb.CurrentSnapshotID(); got != "" {
				t.Fatalf("CurrentSnapshotID = %q after a refused set from %v", got, from)
			}
			if got := sb.SnapshottedAt(); !got.IsZero() {
				t.Fatalf("SnapshottedAt = %v after a refused set from %v", got, from)
			}
		})
	}
}

// TestClearNetworkAndForgetSnapshotAreLegalOnlyAfterABoot: both describe the
// unwinding of a sandbox that HAS a live attachment or a snapshot reference. A
// Pending sandbox has neither, and a Booting/Ready one must not lose the handles
// a later Detach needs.
func TestClearNetworkAndForgetSnapshotAreLegalOnlyAfterABoot(t *testing.T) {
	legal := map[sandbox.State]bool{sandbox.StateStopping: true, sandbox.StateSnapshotting: true, sandbox.StateStopped: true, sandbox.StateFailed: true}
	for _, from := range allStates() {
		t.Run(from.String(), func(t *testing.T) {
			sb := newTestSandbox(t)
			att := validAttachment()
			// Attach while Pending is legal (it is the FIRST wiring step), so the
			// clear's legality is the only thing under test.
			if err := sb.Attach(att); err != nil {
				t.Fatalf("Attach: %v", err)
			}
			moveTo(t, sb, from)

			err := sb.ClearNetwork()
			if legal[from] {
				if err != nil {
					t.Fatalf("ClearNetwork from %v = %v, want nil", from, err)
				}
				if got := sb.Attachment(); got == nil || got.NetworkID() != "" {
					t.Fatalf("sandbox.Attachment = %+v after a legal ClearNetwork, want the handles cleared", got)
				}
				return
			}
			if !errors.Is(err, sandbox.ErrInvalidTransition) {
				t.Fatalf("ClearNetwork from %v = %v, want ErrInvalidTransition", from, err)
			}
			if got := sb.Attachment(); got == nil || got.NetworkID() != att.NetworkID() {
				t.Fatalf("sandbox.Attachment = %+v after a refused ClearNetwork, want the handles kept", got)
			}
		})
	}
}

// TestForgetSnapshotIsLegalOnlyWhereAReferenceCanExist mirrors the call above for
// the snapshot half: the reference is cleared by a DELETE of the snapshot it
// names, which can only happen to a sandbox that once booted.
func TestForgetSnapshotIsLegalOnlyWhereAReferenceCanExist(t *testing.T) {
	legal := map[sandbox.State]bool{sandbox.StateReady: true, sandbox.StateStopping: true, sandbox.StateStopped: true, sandbox.StateFailed: true}
	for _, from := range allStates() {
		t.Run(from.String(), func(t *testing.T) {
			sb := newTestSandbox(t)
			moveTo(t, sb, from)

			err := sb.ForgetSnapshot()
			if legal[from] {
				if err != nil {
					t.Fatalf("ForgetSnapshot from %v = %v, want nil", from, err)
				}
				return
			}
			if !errors.Is(err, sandbox.ErrInvalidTransition) {
				t.Fatalf("ForgetSnapshot from %v = %v, want ErrInvalidTransition", from, err)
			}
		})
	}
}

// allStates is every value of the lifecycle, in a fixed order so a failure names
// the state it happened in.
func allStates() []sandbox.State {
	return []sandbox.State{
		sandbox.StatePending, sandbox.StateBooting, sandbox.StateReady, sandbox.StateStopping,
		sandbox.StateStopped, sandbox.StateFailed, sandbox.StateSnapshotting,
	}
}
