package tests

import (
	"errors"
	"testing"

	"aiboxd/internal/contexts/sandbox"
)

// stopReason is the WIRE reason a sandbox stopped, rendered on the session as
// `stopReason`. It lives on the aggregate rather than in a view because the
// answer must describe the transition that produced the state: a snapshot stop
// and a plain stop both end Stopped, and a reader of the sandbox alone cannot
// tell them apart.
//
// It is NOT a state and gates nothing: a resume clears it, and a transition that
// is illegal still fails on the table. It describes a stop, so it is only legal
// once a teardown has begun (Stopping, Stopped or Failed).
func TestSandboxCarriesStopReason(t *testing.T) {
	sb := newTestSandbox(t)

	if got := sb.StopReason(); got != "" {
		t.Fatalf("a fresh sandbox StopReason = %q, want empty", got)
	}

	moveTo(t, sb, sandbox.StateFailed)
	if err := sb.SetStopReason(sandbox.StopReasonSnapshot); err != nil {
		t.Fatalf("SetStopReason: %v", err)
	}
	if got := sb.StopReason(); got != sandbox.StopReasonSnapshot {
		t.Fatalf("StopReason = %q, want %q", got, sandbox.StopReasonSnapshot)
	}
	if sandbox.StopReasonSnapshot != "snapshot" {
		t.Fatalf("StopReasonSnapshot = %q, want the wire value \"snapshot\"", sandbox.StopReasonSnapshot)
	}

	// Clearing is how a resume says "this sandbox is no longer a parked stop";
	// it must be expressible.
	if err := sb.SetStopReason(""); err != nil {
		t.Fatalf("SetStopReason(\"\"): %v", err)
	}
	if got := sb.StopReason(); got != "" {
		t.Fatalf("after clearing, StopReason = %q, want empty", got)
	}

	// A sandbox that is running has no stop reason to record: the setter refuses
	// it rather than describing a stop that did not happen.
	running := newTestSandbox(t)
	moveTo(t, running, sandbox.StateReady)
	if err := running.SetStopReason(sandbox.StopReasonSnapshot); !errors.Is(err, sandbox.ErrInvalidTransition) {
		t.Fatalf("SetStopReason on a Ready sandbox = %v, want ErrInvalidTransition", err)
	}
	if got := running.StopReason(); got != "" {
		t.Fatalf("StopReason = %q after a refused set, want empty", got)
	}
}
