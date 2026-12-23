package tests

import (
	"net/http"
	"testing"
	"time"

	"aiboxd/internal/adapters/inbound/daemon/handlers/shared"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/sandbox"
)

// TestRefuseSessionFollowsTheStateTable pins every state/flag combination
// shared.RefuseSession answers. The decision comes from sandbox.AssessRecord;
// this test pins the wire contract (status, code and message) that mapping
// produces, so a refactor of the single state table cannot silently change a
// client-facing refusal.
func TestRefuseSessionFollowsTheStateTable(t *testing.T) {
	const sessionID = "sess_sb-1"

	cases := []struct {
		name       string
		state      sandbox.State
		preserved  bool
		wantStatus int
		wantCode   string
		wantMsg    string
	}{
		{
			name:       "ready",
			state:      sandbox.StateReady,
			wantStatus: http.StatusOK,
		},
		{
			name:       "stopped preserved",
			state:      sandbox.StateStopped,
			preserved:  true,
			wantStatus: http.StatusGone,
			wantCode:   httpx.CodeSandboxStopped,
			wantMsg:    `session "sess_sb-1": the sandbox is stopped; resume it (GET ?resume=true) or create a new one`,
		},
		{
			name:       "stopped discarded",
			state:      sandbox.StateStopped,
			wantStatus: http.StatusConflict,
			wantCode:   httpx.CodeSandboxNotResumable,
			wantMsg:    `session "sess_sb-1": the sandbox is stopped and its writable rootfs was not preserved, so it cannot be resumed`,
		},
		{
			name:       "stopping",
			state:      sandbox.StateStopping,
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.CodeSandboxStopping,
			wantMsg:    `session "sess_sb-1": the sandbox is stopping`,
		},
		{
			name:       "snapshotting",
			state:      sandbox.StateSnapshotting,
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   httpx.CodeSandboxSnapshotting,
			wantMsg:    `session "sess_sb-1": the sandbox is snapshotting`,
		},
		{
			name:       "failed",
			state:      sandbox.StateFailed,
			wantStatus: http.StatusConflict,
			wantCode:   httpx.CodeSandboxNotResumable,
			wantMsg:    `session "sess_sb-1": the sandbox failed and has no snapshot to resume`,
		},
		{
			name:       "pending",
			state:      sandbox.StatePending,
			wantStatus: http.StatusConflict,
			wantCode:   httpx.CodeSandboxNotReady,
			wantMsg:    `session "sess_sb-1": the sandbox is pending`,
		},
		{
			name:       "booting",
			state:      sandbox.StateBooting,
			wantStatus: http.StatusConflict,
			wantCode:   httpx.CodeSandboxNotReady,
			wantMsg:    `session "sess_sb-1": the sandbox is booting`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sb := refusalSandbox(t, "sb-1", tc.state, tc.preserved)
			err := shared.RefuseSession(sb, sessionID)
			if tc.wantStatus == http.StatusOK {
				if err != nil {
					t.Fatalf("RefuseSession(%v) = %v, want nil", tc.state, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("RefuseSession(%v) = nil, want %d %s", tc.state, tc.wantStatus, tc.wantCode)
			}
			status, body := httpx.ErrorStatus(err)
			if status != tc.wantStatus {
				t.Errorf("status = %d, want %d", status, tc.wantStatus)
			}
			if body.Err.Code != tc.wantCode {
				t.Errorf("error.code = %q, want %q", body.Err.Code, tc.wantCode)
			}
			if body.Err.Message != tc.wantMsg {
				t.Errorf("error.message = %q, want %q", body.Err.Message, tc.wantMsg)
			}
		})
	}
}

// TestRefuseSessionDecidesFromOneConsistentRecord drives one refusal call at
// Stopped+preserved and one at Stopped+discarded on the same aggregate, through
// its lifecycle. It proves the decision follows the record the aggregate holds
// at each call.
//
// It does NOT observe the aggregate's lock count: a regression that reads State
// and WritablePreserved under separate locks can still pass this test when no
// writer interleaves between them. The single sb.Record() read is a code
// property, not something this black-box test can measure.
func TestRefuseSessionDecidesFromOneConsistentRecord(t *testing.T) {
	sb := newSandbox(t, "sb-1")
	mustAdvanceForRefusal(t, sb, sandbox.StateBooting)
	mustAdvanceForRefusal(t, sb, sandbox.StateReady)
	mustAdvanceForRefusal(t, sb, sandbox.StateStopping)
	if err := sb.SettleStop("", time.Now(), "", true); err != nil {
		t.Fatalf("SettleStop(preserved): %v", err)
	}

	err := shared.RefuseSession(sb, "sess_sb-1")
	if err == nil {
		t.Fatal("RefuseSession(Stopped preserved) = nil, want 410")
	}
	if status, body := httpx.ErrorStatus(err); status != http.StatusGone || body.Err.Code != httpx.CodeSandboxStopped {
		t.Fatalf("Stopped preserved: status = %d code = %q, want 410 %q", status, body.Err.Code, httpx.CodeSandboxStopped)
	}

	if err := sb.NewSession(); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if err := sb.SettleResume(); err != nil {
		t.Fatalf("SettleResume: %v", err)
	}
	mustAdvanceForRefusal(t, sb, sandbox.StateStopping)
	if err := sb.SettleStop("", time.Now(), "", false); err != nil {
		t.Fatalf("SettleStop(discarded): %v", err)
	}

	err = shared.RefuseSession(sb, "sess_sb-1")
	if err == nil {
		t.Fatal("RefuseSession(Stopped discarded) = nil, want 409")
	}
	if status, body := httpx.ErrorStatus(err); status != http.StatusConflict || body.Err.Code != httpx.CodeSandboxNotResumable {
		t.Fatalf("Stopped discarded: status = %d code = %q, want 409 %q", status, body.Err.Code, httpx.CodeSandboxNotResumable)
	}
}

// refusalSandbox builds an aggregate in state, using only legal transitions.
func refusalSandbox(t *testing.T, name string, state sandbox.State, preserved bool) *sandbox.Sandbox {
	t.Helper()
	sb := newSandbox(t, name)
	switch state {
	case sandbox.StatePending:
	case sandbox.StateBooting:
		mustAdvanceForRefusal(t, sb, sandbox.StateBooting)
	case sandbox.StateReady:
		mustAdvanceForRefusal(t, sb, sandbox.StateBooting)
		mustAdvanceForRefusal(t, sb, sandbox.StateReady)
	case sandbox.StateStopping:
		mustAdvanceForRefusal(t, sb, sandbox.StateBooting)
		mustAdvanceForRefusal(t, sb, sandbox.StateReady)
		mustAdvanceForRefusal(t, sb, sandbox.StateStopping)
	case sandbox.StateSnapshotting:
		mustAdvanceForRefusal(t, sb, sandbox.StateBooting)
		mustAdvanceForRefusal(t, sb, sandbox.StateReady)
		mustAdvanceForRefusal(t, sb, sandbox.StateSnapshotting)
	case sandbox.StateStopped:
		mustAdvanceForRefusal(t, sb, sandbox.StateBooting)
		mustAdvanceForRefusal(t, sb, sandbox.StateReady)
		mustAdvanceForRefusal(t, sb, sandbox.StateStopping)
		if err := sb.SettleStop("", time.Now(), "", preserved); err != nil {
			t.Fatalf("SettleStop(preserved=%v): %v", preserved, err)
		}
	case sandbox.StateFailed:
		mustAdvanceForRefusal(t, sb, sandbox.StateFailed)
	default:
		t.Fatalf("unsupported state %v", state)
	}
	if got := sb.State(); got != state {
		t.Fatalf("sandbox state = %v, want %v", got, state)
	}
	return sb
}

func mustAdvanceForRefusal(t *testing.T, sb *sandbox.Sandbox, to sandbox.State) {
	t.Helper()
	if err := sb.Advance(to); err != nil {
		t.Fatalf("Advance(%v) from %v: %v", to, sb.State(), err)
	}
}
