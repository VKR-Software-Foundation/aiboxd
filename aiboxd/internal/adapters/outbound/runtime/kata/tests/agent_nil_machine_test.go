package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/guest"
	"testing"
)

// TestAgentProvisionAndResumeRejectNilMachine pins that a nil machine is an
// error rather than a panic: both verbs used to read m.Ref() before any guard.
func TestAgentProvisionAndResumeRejectNilMachine(t *testing.T) {
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	ctx := withAgentTimeout(t)

	if err := a.Provision(ctx, nil, testGuestSpec()); err == nil {
		t.Error("Provision(nil machine) = nil, want an error")
	}
	if err := a.Resume(ctx, nil, testGuestSpec()); err == nil {
		t.Error("Resume(nil machine) = nil, want an error")
	}
}
