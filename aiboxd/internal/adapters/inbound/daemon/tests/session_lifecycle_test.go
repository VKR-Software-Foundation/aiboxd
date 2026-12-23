package tests

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/inbound/daemon/handlers"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/sandbox"
)

// TestCreateReturnsSandboxSessionRoutes: the create body is capture.jsonl:1's
// body and the response is exactly the three top-level keys the SDK's
// SandboxAndSessionResponse requires (validators.js:254-259), with routes
// always present as an array and the session id derived from the name.
func TestCreateReturnsSandboxSessionRoutes(t *testing.T) {
	h := newHarness(t)
	name := "my-sandbox"
	rec := h.post(t, "/v3/sandboxes", createBody(name))

	if rec.Code != http.StatusOK {
		t.Fatalf("create: status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("create: content-type = %q, want application/json", got)
	}

	keys := topLevelKeys(t, rec)
	// Declaration order, which is the order the golden fixture pins
	// (testdata/create_sandbox.json, capture.jsonl:2).
	if strings.Join(keys, ",") != "sandbox,session,routes" {
		t.Errorf("create: top-level keys = %v, want exactly sandbox, session, routes", keys)
	}

	var body daemon.CreateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("create: body %s is not the create response: %v", rec.Body.String(), err)
	}
	if body.Sandbox.Name != name {
		t.Errorf("sandbox.name = %q, want %q", body.Sandbox.Name, name)
	}
	if want := sandbox.SessionID(name, 1); body.Sandbox.CurrentSessionID != want || body.Session.ID != want {
		t.Errorf("currentSessionId=%q session.id=%q, want %q for both",
			body.Sandbox.CurrentSessionID, body.Session.ID, want)
	}
	if body.Sandbox.Status != wireRunning || body.Session.Status != wireRunning {
		t.Errorf("status = %q/%q, want %q after a successful create", body.Sandbox.Status, body.Session.Status, wireRunning)
	}
	if body.Sandbox.Persistent {
		t.Error("sandbox.persistent = true; this backend keeps nothing")
	}
	if body.Routes == nil {
		t.Error("routes is null; the SDK requires an array (an omitted or null value fails validators.js:254-259)")
	}
	if len(body.Routes) != 1 || body.Routes[0].DHCPort != 3000 {
		t.Errorf("routes = %v, want one route for the requested port 3000", body.Routes)
	}
	if body.Session.Region != handlers.DefaultRegion {
		t.Errorf("session.region = %q, want %q", body.Session.Region, handlers.DefaultRegion)
	}
	if body.Session.Timeout != 60000 {
		t.Errorf("session.timeout = %d, want the requested 60000", body.Session.Timeout)
	}
	if body.Session.Cwd != handlers.DefaultCwd {
		t.Errorf("session.cwd = %q, want %q", body.Session.Cwd, handlers.DefaultCwd)
	}
	if body.Sandbox.CreatedAt <= 0 || body.Session.RequestedAt <= 0 {
		t.Errorf("timestamps = %d/%d, want unix milliseconds", body.Sandbox.CreatedAt, body.Session.RequestedAt)
	}

	// The requested port is reported only through routes; no other top-level
	// key may echo a port.
	if _, ok := topLevelKeysContaining(t, rec, "port"); ok {
		t.Error("create response echoes a port field; routes is the only port surface")
	}
}

// TestGetStoppedSandboxIs200: Sandbox.get is NOT wrapped in withResume
// (sandbox.js:490-518 vs :649-660), so a stopped sandbox must still describe
// itself; see the rationale in handlers/sandbox_get.go.
func TestGetStoppedSandboxIs200(t *testing.T) {
	h := newHarness(t)
	h.create(t, "stopped-one")
	h.stop(t, "sess_stopped-one")

	rec := h.get(t, "/v2/sandboxes/stopped-one?projectId=prj_x")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var body daemon.SandboxAndSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Session.Status != wireStopped {
		t.Errorf("session.status = %q, want %q", body.Session.Status, wireStopped)
	}
	if body.Sandbox.Status != wireStopped {
		t.Errorf("sandbox.status = %q, want %q", body.Sandbox.Status, wireStopped)
	}
	if body.Sandbox.Name != "stopped-one" {
		t.Errorf("sandbox.name = %q, want stopped-one", body.Sandbox.Name)
	}
}

// TestGetResumeOnStoppedIsANewEpoch is the deliberate contract change from
// TestGetResumeOnStoppedIs409NotGone: an explicit resume=true on a stopped
// sandbox whose stop PRESERVED the rootfs boots a new session epoch, so it is a
// 200 carrying a NEW session id — not the 409 that described a backend with no
// resume.
//
// The 409 half of the old contract is still real, and is pinned where it now
// lives: a stop that DISCARDED the disk is TestGetResumeNeverAnswers410's
// "stopped, discarded" row.
func TestGetResumeOnStoppedIsANewEpoch(t *testing.T) {
	h := newHarness(t)
	firstBoot := h.servedThenStopped(t, "s")

	rec := h.get(t, "/v2/sandboxes/s?resume=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("resume on stopped: status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var body daemon.SandboxAndSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Resumed == nil || !*body.Resumed {
		t.Fatalf("resumed = %v, want true", body.Resumed)
	}
	wantID := sandbox.SessionID("s", 2)
	if body.Session.ID != wantID || body.Sandbox.CurrentSessionID != wantID {
		t.Errorf("session.id = %q, currentSessionId = %q, want both %q",
			body.Session.ID, body.Sandbox.CurrentSessionID, wantID)
	}
	if body.Session.ID == firstBoot {
		t.Errorf("the session id did not move past %q", firstBoot)
	}
	if body.Session.Status != wireRunning || body.Sandbox.Status != wireRunning {
		t.Errorf("status = %q/%q, want running/running", body.Session.Status, body.Sandbox.Status)
	}

	// A NEW sandbox: resume on a running one is a 200 with the normal body, and
	// resumed:false says nothing was booted.
	h.create(t, "live")
	rec = h.get(t, "/v2/sandboxes/live?resume=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("resume on running: status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Resumed == nil || *body.Resumed {
		t.Errorf("resumed on a running sandbox = %v, want false", body.Resumed)
	}
	if body.Session.Status != wireRunning || body.Sandbox.CurrentSessionID != sandbox.SessionID("live", 1) {
		t.Errorf("resume on running: status=%q currentSessionId=%q", body.Session.Status, body.Sandbox.CurrentSessionID)
	}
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

	var body daemon.SessionResponse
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
		var got daemon.SessionResponse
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
	var got daemon.SandboxAndSessionResponse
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
	var got daemon.SandboxAndSessionResponse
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

// TestGetResumeReturnsANewEpoch: GET ?resume=true on a stopped, preserved
// sandbox boots a new session and answers 200 with resumed:true, the new id in
// BOTH fields, and status running.
//
// MUTATION: answer the pre-resume aggregate (drop the ResumeResult.Sandbox) →
// the session id and the sandbox's currentSessionId disagree, red.
func TestGetResumeReturnsANewEpoch(t *testing.T) {
	h := newHarness(t)
	firstBoot := h.servedThenStopped(t, "r1")

	rec := h.get(t, "/v2/sandboxes/r1?resume=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("resume: status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var body daemon.SandboxAndSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Resumed == nil || !*body.Resumed {
		t.Fatalf("resumed = %v, want true: the client asked for a resume and got one", body.Resumed)
	}
	wantID := sandbox.SessionID("r1", 2)
	if body.Session.ID != wantID || body.Sandbox.CurrentSessionID != wantID {
		t.Errorf("session.id = %q, currentSessionId = %q, want both %q",
			body.Session.ID, body.Sandbox.CurrentSessionID, wantID)
	}
	if body.Session.ID == firstBoot {
		t.Errorf("the session id did not move: %q", firstBoot)
	}
	if body.Session.Status != wireRunning || body.Sandbox.Status != wireRunning {
		t.Errorf("status = %q/%q, want running/running", body.Session.Status, body.Sandbox.Status)
	}
	// The recorded view survives the boot: a resume does not invent a region.
	if body.Session.Cwd != handlers.DefaultCwd {
		t.Errorf("session.cwd = %q, want the recorded %q", body.Session.Cwd, handlers.DefaultCwd)
	}
}

// TestPlainGetIsUnchangedByResume: a plain GET answers 200 for every state and
// carries NO "resumed" key — a client that never asked for a resume must not see
// a field telling it one happened (Sandbox.get is not wrapped in withResume,
// sandbox.js:490-518).
//
// MUTATION: always emit resumed → the stopped row is red.
func TestPlainGetIsUnchangedByResume(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, h *harness) string
		want    string
	}{
		{"ready", func(t *testing.T, h *harness) string { return h.create(t, "live").Sandbox.Name }, wireRunning},
		{"stopped preserved", func(t *testing.T, h *harness) string {
			h.servedThenStopped(t, "kept")
			return "kept"
		}, wireStopped},
		{"failed", func(t *testing.T, h *harness) string {
			return parkedSandbox(t, h, "dead", sandbox.StateFailed).ID()
		}, wireFailed},
		{"snapshotting", func(t *testing.T, h *harness) string {
			return parkedSandbox(t, h, "capturing", sandbox.StateSnapshotting).ID()
		}, "snapshotting"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			name := tc.arrange(t, h)

			rec := h.get(t, "/v2/sandboxes/"+name)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
			}
			for _, k := range topLevelKeys(t, rec) {
				if k == "resumed" {
					t.Errorf("a plain GET carries \"resumed\"; only ?resume=true may answer it")
				}
			}
			var body daemon.SandboxAndSessionResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if body.Sandbox.Status != tc.want {
				t.Errorf("sandbox.status = %q, want %q", body.Sandbox.Status, tc.want)
			}
			if body.Session.Status != tc.want {
				t.Errorf("session.status = %q, want %q", body.Session.Status, tc.want)
			}
		})
	}
}

// TestStaleSessionIDOnStopIs410: the stop route is the ONE session route whose
// use case owns the epoch check (StopSession), and it must agree with the
// routes that own it in the adapter.
func TestStaleSessionIDOnStopIs410(t *testing.T) {
	h := newHarness(t)
	stale := h.servedThenStopped(t, "s")
	if _, err := h.resumeUC.ResumeSandbox(context.Background(), sandbox.ResumeCommand{
		ID: "s", DNS: []string{"203.0.113.9"},
	}); err != nil {
		t.Fatalf("resume: %v", err)
	}

	rec := h.post(t, "/v2/sandboxes/sessions/"+stale+"/stop", nil)
	if rec.Code != http.StatusGone {
		t.Fatalf("stale stop: status = %d, want 410; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != httpx.CodeSandboxStopped {
		t.Errorf("error.code = %q, want %q", code, httpx.CodeSandboxStopped)
	}
	// The live sandbox survived the stale stop.
	if live := h.statusOf(t, "s"); live != wireRunning {
		t.Errorf("the running sandbox is %q after a stale stop, want running", live)
	}
}

// TestStopSessionIsIdempotentlyStopped: a repeat stop of a stopped sandbox is
// 200, and the sandbox stays stopped with its preserved disk intact so a resume
// is still possible afterwards. The second stop must not re-preserve or discard.
func TestStopSessionIsIdempotentlyStopped(t *testing.T) {
	h := newHarness(t)
	sessionID := h.servedThenStopped(t, "twice")
	preserved := len(h.artifacts.Preserved())

	rec := h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/stop", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("second stop: status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	if got := len(h.artifacts.Preserved()); got != preserved {
		t.Errorf("the second stop preserved again (%d → %d)", preserved, got)
	}
	if got := h.statusOf(t, "twice"); got != wireStopped {
		t.Errorf("status = %q, want stopped", got)
	}
}
