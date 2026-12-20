package tests

import (
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/contexts/sandbox"
)

// TestAssessIsTheStateRefusalTable pins the ONE table that decides whether a
// verb that needs a live guest may proceed.
//
// Exec, RunCommand and the snapshot service all ask this question, and before the
// P2 split each had its own answer — the drift that let a command and a session
// request on the same sandbox disagree. Assess states it once, in the package that
// owns the states, and the callers forward.
//
// The table is pinned per state rather than per message: what a caller acts on is
// the SENTINEL (410 resumes, 422 retries, 409 is terminal), and a refactor that
// swapped two states' answers while keeping both sentinels in use would pass a
// message-only test.
func TestAssessIsTheStateRefusalTable(t *testing.T) {
	tests := []struct {
		name      string
		state     sandbox.State
		preserved bool
		want      error
	}{
		{name: "ready", state: sandbox.StateReady, want: nil},
		{name: "stopped preserved", state: sandbox.StateStopped, preserved: true, want: sandbox.ErrSandboxStopped},
		{name: "stopped discarded", state: sandbox.StateStopped, preserved: false, want: sandbox.ErrSandboxNotResumable},
		{name: "stopping", state: sandbox.StateStopping, want: sandbox.ErrSandboxStopping},
		{name: "snapshotting", state: sandbox.StateSnapshotting, want: sandbox.ErrSandboxSnapshotting},
		{name: "failed", state: sandbox.StateFailed, want: sandbox.ErrSandboxNotResumable},
		{name: "pending", state: sandbox.StatePending, want: sandbox.ErrNotReady},
		{name: "booting", state: sandbox.StateBooting, want: sandbox.ErrNotReady},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sb := newTestSandbox(t)
			moveTo(t, sb, tc.state)
			if tc.preserved {
				if err := sb.SetWritablePreserved(true); err != nil {
					t.Fatalf("SetWritablePreserved: %v", err)
				}
			}

			err := sandbox.Assess(sb)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("Assess(%v) = %v, want nil", tc.state, err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("Assess(%v) = %v, want %v", tc.state, err, tc.want)
			}
		})
	}
}

// TestAssessNamesTheSandbox: the refusal is what a client reads, so it has to say
// WHICH sandbox it is about. A table that returned the bare sentinel would make
// every 410 in a multi-sandbox log identical.
func TestAssessNamesTheSandbox(t *testing.T) {
	sb := newTestSandbox(t)
	moveTo(t, sb, sandbox.StateStopping)

	err := sandbox.Assess(sb)
	if err == nil {
		t.Fatal("Assess on a Stopping sandbox = nil, want a refusal")
	}
	if !errors.Is(err, sandbox.ErrSandboxStopping) {
		t.Fatalf("Assess = %v, want sandbox.ErrSandboxStopping", err)
	}
	if got := err.Error(); !strings.Contains(got, sb.ID()) {
		t.Fatalf("Assess error %q does not name sandbox %q", got, sb.ID())
	}
}
