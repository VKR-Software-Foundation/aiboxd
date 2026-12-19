package domain

import "testing"

// stopReason is the WIRE reason a sandbox stopped, rendered on the session as
// `stopReason`. It lives on the aggregate rather than in a view because the
// answer must describe the transition that produced the state: a snapshot stop
// and a plain stop both end Stopped, and a reader of the sandbox alone cannot
// tell them apart.
//
// It is NOT a state and gates nothing: a resume clears it, and a transition that
// is illegal still fails on the table.
func TestSandboxCarriesStopReason(t *testing.T) {
	sb := newTestSandbox(t)

	if got := sb.StopReason(); got != "" {
		t.Fatalf("a fresh sandbox StopReason = %q, want empty", got)
	}

	sb.SetStopReason(StopReasonSnapshot)
	if got := sb.StopReason(); got != StopReasonSnapshot {
		t.Fatalf("StopReason = %q, want %q", got, StopReasonSnapshot)
	}
	if StopReasonSnapshot != "snapshot" {
		t.Fatalf("StopReasonSnapshot = %q, want the wire value \"snapshot\"", StopReasonSnapshot)
	}

	// Clearing is how the resume path says "this sandbox is no longer a parked
	// stop"; it must be expressible.
	sb.SetStopReason("")
	if got := sb.StopReason(); got != "" {
		t.Fatalf("after clearing, StopReason = %q, want empty", got)
	}
}
