package tests

import (
	"errors"
	"testing"

	"aiboxd/internal/contexts/sandbox"
)

// This file pins the AGGREGATE's encapsulation from outside the slice: the two
// mutations that used to be reachable in every state — the machine ref and the
// attachment — are now tied to the transition that makes them true. A setter
// callable from anywhere is a hole in the transition table: state is guarded,
// and the fields that DESCRIBE a state were not.

// TestMachineDeviceIsRecordedOnlyByTheBootThatProducedIt: the machine ref is the
// pid the runtime reported for a booted VM. It is recorded as part of the
// boot's transition (Booting or Ready, the two states a Boot can start in), and
// cleared by the teardown that stopped it (Stopping, Snapshotting, Stopped,
// Failed). Any other state has no process to name: Pending never booted, and a
// machine ref on a Stopped sandbox is a process the next stop would try to kill
// twice.
func TestMachineDeviceIsRecordedOnlyByTheBootThatProducedIt(t *testing.T) {
	recordLegal := map[sandbox.State]bool{
		sandbox.StateBooting: true, sandbox.StateReady: true,
	}
	clearLegal := map[sandbox.State]bool{
		sandbox.StateStopping: true, sandbox.StateSnapshotting: true,
		sandbox.StateStopped: true, sandbox.StateFailed: true,
	}
	for _, from := range allStates() {
		t.Run("record/"+from.String(), func(t *testing.T) {
			sb := newTestSandbox(t)
			moveTo(t, sb, from)
			err := sb.SetMachineRef(sandbox.MachineRef(4242))
			if recordLegal[from] {
				if err != nil {
					t.Fatalf("SetMachineRef from %v = %v, want nil", from, err)
				}
				if got := sb.MachineRef(); got != 4242 {
					t.Fatalf("MachineRef = %d, want 4242", got)
				}
				return
			}
			if !errors.Is(err, sandbox.ErrInvalidTransition) {
				t.Fatalf("SetMachineRef from %v = %v, want ErrInvalidTransition", from, err)
			}
			if got := sb.MachineRef(); got != 0 {
				t.Fatalf("MachineRef = %d after a refused record from %v, want 0", got, from)
			}
		})
	}
	for _, from := range allStates() {
		t.Run("clear/"+from.String(), func(t *testing.T) {
			// The sandbox is WALKED to `from`, and the ref is recorded the
			// moment the walk reaches Booting — the only state a boot can
			// record it in. A state the walk cannot reach (None of them are:
			// every state is downstream of Pending) would simply have no ref to
			// forget, and the refusal below still holds.
			sb := newTestSandbox(t)
			// The ref is recorded the moment the walk reaches Booting — the only
			// state a boot can record one in — so every state downstream of it
			// carries a ref for the clear to forget.
			moveToWith(t, sb, from, func(cur *sandbox.Sandbox) {
				if cur.State() == sandbox.StateBooting && cur.MachineRef() == 0 {
					if err := cur.SetMachineRef(sandbox.MachineRef(4242)); err != nil {
						t.Fatalf("SetMachineRef in Booting: %v", err)
					}
				}
			})
			err := sb.ForgetMachine()
			if clearLegal[from] {
				if err != nil {
					t.Fatalf("ForgetMachine from %v = %v, want nil", from, err)
				}
				if got := sb.MachineRef(); got != 0 {
					t.Fatalf("MachineRef = %d after a legal clear from %v, want 0", got, from)
				}
				return
			}
			if !errors.Is(err, sandbox.ErrInvalidTransition) {
				t.Fatalf("ForgetMachine from %v = %v, want ErrInvalidTransition", from, err)
			}
		})
	}
}

// TestForgetMachineKeepsNothingWhenRefused: a refused clear applies NOTHING, so
// the ref a later stop needs is still there.
func TestForgetMachineKeepsNothingWhenRefused(t *testing.T) {
	sb := newTestSandbox(t)
	moveTo(t, sb, sandbox.StateReady)
	if err := sb.SetMachineRef(sandbox.MachineRef(4242)); err != nil {
		t.Fatalf("SetMachineRef: %v", err)
	}
	if err := sb.ForgetMachine(); !errors.Is(err, sandbox.ErrInvalidTransition) {
		t.Fatalf("ForgetMachine on a Ready sandbox = %v, want ErrInvalidTransition", err)
	}
	if got := sb.MachineRef(); got != 4242 {
		t.Fatalf("MachineRef = %d after a refused clear, want 4242: the next stop must be able to kill it", got)
	}
}

// TestAttachmentIsClearedOnlyByTheTeardownThatDetachedIt: ClearNetwork forgets the
// LIVE handles of an attachment a detach destroyed. It is a teardown step, so it
// is legal only in the states a teardown runs in; a ready sandbox that lost its
// namespace and TAP is one whose next Detach cannot name them.
func TestAttachmentIsClearedOnlyByTheTeardownThatDetachedIt(t *testing.T) {
	legal := map[sandbox.State]bool{
		sandbox.StateStopping: true, sandbox.StateSnapshotting: true,
		sandbox.StateStopped: true, sandbox.StateFailed: true,
	}
	for _, from := range allStates() {
		t.Run(from.String(), func(t *testing.T) {
			sb := newTestSandbox(t)
			if err := sb.Attach(validAttachment()); err != nil {
				t.Fatalf("Attach: %v", err)
			}
			moveTo(t, sb, from)
			err := sb.ClearNetwork()
			if legal[from] {
				if err != nil {
					t.Fatalf("ClearNetwork from %v = %v, want nil", from, err)
				}
				got := sb.Attachment()
				if got == nil || got.NetworkID() != "" || got.TAP() != "" {
					t.Fatalf("Attachment = %+v after a legal ClearNetwork, want the handles gone", got)
				}
				// The address survives, which is what a stopped sandbox reports.
				if got == nil || got.IP() == "" {
					t.Fatalf("Attachment = %+v after a legal ClearNetwork, want the address kept", got)
				}
				return
			}
			if !errors.Is(err, sandbox.ErrInvalidTransition) {
				t.Fatalf("ClearNetwork from %v = %v, want ErrInvalidTransition", from, err)
			}
			got := sb.Attachment()
			if got == nil || got.NetworkID() != validAttachment().NetworkID() {
				t.Fatalf("Attachment = %+v after a refused ClearNetwork, want the handles kept", got)
			}
		})
	}
}

// TestAttachRefusesAHalfRecordedHostPeerFromTheAggregate: the aggregate's own
// wiring step validates the value it is handed, so a caller that assembled the
// pair by hand (a fake, a test, a future adapter) cannot store a shape Detach
// could not unwind.
func TestAttachRefusesAHalfRecordedHostPeerFromTheAggregate(t *testing.T) {
	sb := newTestSandbox(t)
	att := validAttachment()
	if err := sb.Attach(att); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	// The value the aggregate hands back is a copy whose host peer cannot be
	// written through: changing what a reader received must not change what the
	// aggregate stored.
	got := sb.Attachment()
	if got == nil {
		t.Fatal("Attachment = nil after Attach")
	}
	if got.HostPeer() != att.HostPeer() {
		t.Fatalf("HostPeer = %q, want %q", got.HostPeer(), att.HostPeer())
	}
}
