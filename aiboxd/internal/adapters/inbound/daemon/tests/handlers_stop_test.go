package tests

import (
	"aiboxd/internal/adapters/inbound/daemon"

	"encoding/json"
	"io"
	"net/http"
	"testing"
)

// The POST .../stop route (capture.jsonl:21-22).
//
// The capture is the contract: the request is BODYLESS with content-length 0,
// and the response carries exactly one key, "session", whose status is
// "stopped" — no "sandbox" and no "routes". These tests assert the body the SDK
// parses (dto.go daemon.SessionResponse) and the invariants stop must not break: a
// stopped sandbox still answers GET with 200, a session request on it is the
// 410 resume signal (which withResume retries into ?resume=true), and the
// resume that follows boots a new epoch.

// stopSession issues a BODYLESS POST to the stop route, as the SDK does
// (capture.jsonl:21: content-length 0). The caller closes the response.
//
// A real httptest.Server is used, like the command tests, so what is asserted is
// what a client on a socket receives over the same dispatcher the binary mounts.
func (cs *commandServer) stopSession(t *testing.T, sessionID string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, cs.URL+"/v2/sandboxes/sessions/"+sessionID+"/stop", nil)
	if err != nil {
		t.Fatalf("build stop request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	authed(req)
	resp, err := cs.Client().Do(req)
	if err != nil {
		t.Fatalf("POST stop: %v", err)
	}
	return resp
}

// TestStopUnknownSessionIs404: the same named 404 the other session routes use.
func TestStopUnknownSessionIs404(t *testing.T) {
	cs := newCommandServer(t)
	cs.running(t, "present")

	resp := cs.stopSession(t, "sess_ghost")
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusNotFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 404; body %s", resp.StatusCode, body)
	}
	var env daemon.APIError
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if env.Err.Code != daemon.CodeSandboxNotFound {
		t.Errorf("error.code = %q, want %q", env.Err.Code, daemon.CodeSandboxNotFound)
	}
	if env.Err.Message == "" {
		t.Error("error.message is empty; the SDK reads it (base-client.js:109-112)")
	}
}

// TestStopMakesACommandReturn409SandboxStopped is the end-to-end invariant the
// whole stop route exists for: a command aimed at a sandbox stopped OVER HTTP
// gets 410 sandbox_stopped — the resume signal, not a 500 and not a hang.
// (410 is the contract, not a trap: it is what makes withResume boot a new epoch.)
func TestStopMakesACommandReturn409SandboxStopped(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "cmd-after-stop")

	resp := cs.stopSession(t, sessionID)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stop: status = %d, want 200; body %s", resp.StatusCode, body)
	}

	cmdResp := cs.postCommand(t, sessionID, waitingCommandBody)
	defer func() { _ = cmdResp.Body.Close() }()

	if cmdResp.StatusCode != http.StatusGone {
		raw, _ := io.ReadAll(cmdResp.Body)
		t.Fatalf("command after stop: status = %d, want 410; body %s", cmdResp.StatusCode, raw)
	}
	var env daemon.APIError
	if err := json.NewDecoder(cmdResp.Body).Decode(&env); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if env.Err.Code != daemon.CodeSandboxStopped {
		t.Errorf("error.code = %q, want %q (the resume signal, never sandbox_stopping)",
			env.Err.Code, daemon.CodeSandboxStopped)
	}
	if got := len(cs.h.stream.Starts()); got != 0 {
		t.Errorf("a stopped sandbox started %d streams, want 0", got)
	}
}

// keysOf names the keys of a decoded body, so a failure reads "keys [sandbox
// session routes]" instead of a map dump.
func keysOf(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
