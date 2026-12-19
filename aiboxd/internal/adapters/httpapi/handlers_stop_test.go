package httpapi

import (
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
// parses (dto.go SessionResponse) and the invariants stop must not break: a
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

// TestStopReturnsTheSessionAsStopped: the captured exchange, byte for byte.
func TestStopReturnsTheSessionAsStopped(t *testing.T) {
	cs := newCommandServer(t)
	created := cs.h.create(t, "stopper")
	sessionID := created.Session.ID

	resp := cs.stopSession(t, sessionID)
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body %s", resp.StatusCode, body)
	}

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	// The body has ONE key. Decoding into a map first is what makes "session
	// and nothing else" assertable: the typed DTO cannot represent an extra key
	// and would silently drop it.
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("body %q is not JSON: %v", raw, err)
	}
	if len(keys) != 1 {
		t.Fatalf("body has keys %v, want exactly [session] (capture.jsonl:22)", keysOf(keys))
	}
	if _, ok := keys["session"]; !ok {
		t.Fatalf("body has keys %v, want [session]", keysOf(keys))
	}

	var body SessionResponse
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("body %q is not a SessionResponse: %v", raw, err)
	}
	if body.Session.ID != sessionID {
		t.Errorf("session.id = %q, want %q", body.Session.ID, sessionID)
	}
	if body.Session.Status != wireStopped {
		t.Errorf("session.status = %q, want %q", body.Session.Status, wireStopped)
	}
	// The rest of the session is the SAME field set the create response
	// carried: the stop body is not a reduced view.
	if body.Session.Memory != created.Session.Memory {
		t.Errorf("session.memory = %d, want the created %d", body.Session.Memory, created.Session.Memory)
	}
	if body.Session.VCPUs != created.Session.VCPUs {
		t.Errorf("session.vcpus = %d, want the created %d", body.Session.VCPUs, created.Session.VCPUs)
	}
	if body.Session.Region != created.Session.Region {
		t.Errorf("session.region = %q, want the created %q", body.Session.Region, created.Session.Region)
	}
	if body.Session.Cwd != created.Session.Cwd {
		t.Errorf("session.cwd = %q, want the created %q", body.Session.Cwd, created.Session.Cwd)
	}
	if body.Session.CreatedAt != created.Session.CreatedAt {
		t.Errorf("session.createdAt = %d, want the created %d", body.Session.CreatedAt, created.Session.CreatedAt)
	}
	if body.Session.RequestedAt != created.Session.RequestedAt {
		t.Errorf("session.requestedAt = %d, want the created %d", body.Session.RequestedAt, created.Session.RequestedAt)
	}
	if body.Session.Timeout != created.Session.Timeout {
		t.Errorf("session.timeout = %d, want the created %d", body.Session.Timeout, created.Session.Timeout)
	}
}

// TestStopIsIdempotent: stopping an already-stopped sandbox is 200, not an
// error. The SDK may call it twice, and the runtime documents Stop as safe for
// an exited VM.
func TestStopIsIdempotent(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "twice")
	// A counted machine stop is the observable "it really stopped once": the
	// fake runtime records every Stop, so a second teardown behind the 200
	// would show up here.
	before := len(cs.h.runtimeStops())

	for i := 1; i <= 2; i++ {
		resp := cs.stopSession(t, sessionID)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("stop #%d: status = %d, want 200; body %s", i, resp.StatusCode, body)
		}
		var got SessionResponse
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("stop #%d: body %q is not a SessionResponse: %v", i, body, err)
		}
		if got.Session.Status != wireStopped {
			t.Errorf("stop #%d: session.status = %q, want %q", i, got.Session.Status, wireStopped)
		}
	}

	// The state really is terminal: exactly one machine stop side effect, so
	// the second call was a no-op rather than a second teardown going
	// unnoticed behind a 200.
	if got := len(cs.h.runtimeStops()) - before; got != 1 {
		t.Fatalf("stop stopped the machine %d times, want exactly 1", got)
	}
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
	var env APIError
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if env.Err.Code != CodeSandboxNotFound {
		t.Errorf("error.code = %q, want %q", env.Err.Code, CodeSandboxNotFound)
	}
	if env.Err.Message == "" {
		t.Error("error.message is empty; the SDK reads it (base-client.js:109-112)")
	}
}

// TestStopMakesAGetReturn200Stopped: the get route's stopped-is-200 contract
// (decision #1989) must survive a stop that arrived over HTTP.
func TestStopMakesAGetReturn200Stopped(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "after-stop")

	resp := cs.stopSession(t, sessionID)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stop: status = %d, want 200; body %s", resp.StatusCode, body)
	}

	rec := cs.h.get(t, "/v2/sandboxes/after-stop")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET after stop: status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var got SandboxAndSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("GET after stop: body %q is not a sandbox+session: %v", rec.Body.String(), err)
	}
	if got.Session.Status != wireStopped {
		t.Errorf("session.status = %q, want %q", got.Session.Status, wireStopped)
	}
	if got.Sandbox.Status != wireStopped {
		t.Errorf("sandbox.status = %q, want %q (the same enum, validators.js:220)", got.Sandbox.Status, wireStopped)
	}
}

// TestStopMakesResumeReturnTheNextEpoch: a resume=true after a stop that
// PRESERVED the disk boots a new session (200, resumed:true). The old
// expectation — 409 sandbox_not_resumable — described a backend that could not
// resume; the resume use case is wired, so this is the deliberate contract change.
// The 409 half (a stop that DISCARDED the disk) is
// TestGetResumeNeverAnswers410's "stopped, discarded" row.
func TestStopMakesResumeReturnTheNextEpoch(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "no-resume")

	resp := cs.stopSession(t, sessionID)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stop: status = %d, want 200; body %s", resp.StatusCode, body)
	}

	rec := cs.h.get(t, "/v2/sandboxes/no-resume?resume=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET ?resume=true after stop: status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var got SandboxAndSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode resume body: %v", err)
	}
	if got.Resumed == nil || !*got.Resumed {
		t.Fatalf("resumed = %v, want true", got.Resumed)
	}
	if got.Session.ID == sessionID {
		t.Errorf("session.id = %q, want a NEW epoch's id, not the one that was stopped", sessionID)
	}
	if got.Session.Status != wireRunning {
		t.Errorf("session.status = %q, want %q", got.Session.Status, wireRunning)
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
	var env APIError
	if err := json.NewDecoder(cmdResp.Body).Decode(&env); err != nil {
		t.Fatalf("decode error envelope: %v", err)
	}
	if env.Err.Code != CodeSandboxStopped {
		t.Errorf("error.code = %q, want %q (the resume signal, never sandbox_stopping)",
			env.Err.Code, CodeSandboxStopped)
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
