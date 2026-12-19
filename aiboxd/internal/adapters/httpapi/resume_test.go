package httpapi

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"aiboxd/internal/app"
	"aiboxd/internal/domain"
)

// The HTTP surface of resume, and the epoch-aware session resolution
// every session-scoped route now needs.
//
// # Why the session id had to stop being derived
//
// views.go's sessionIDFor was sound only while StateStopped was TERMINAL: the
// derived id could never describe a second boot. Resume moves Stopped → Booting,
// so the sandbox now serves a NEW epoch under the SAME name, and
// handlers_sandbox.go renders `sess_<name>_<n>` for later epochs. Recovering the
// sandbox id by stripping "sess_" (sandboxIDFor) would then read "sess_sb-1_2"
// as the sandbox "sb-1_2" — a lookup that silently misses, or, worse, finds a
// DIFFERENT sandbox. Every session-scoped route therefore parses the id STRICTLY
// (domain.ParseSessionID), resolves the sandbox through the repo, and refuses an
// id that names an epoch the sandbox has left.
//
// # Why the refusals differ per route
//
// The SDK's withResume retries 410, so a 410 must NEVER be the answer to a
// session request that was not itself the resume:
//
//	Ready                 → proceed
//	Stopped, preserved    → 410 sandbox_stopped (resume me)
//	Stopped, discarded    → 409 sandbox_not_resumable
//	Failed                → 409 sandbox_not_resumable
//	Stopping              → 422 sandbox_stopping
//	Snapshotting          → 422 sandbox_snapshotting
//	Pending/Booting       → 409 sandbox_not_ready
//
// GET ?resume=true IS the resume, so it never answers 410: Stopping and
// Snapshotting are 422, a refused resume is 409, an unknown name is 404.

// refusal is the wire answer a request gets.
type refusal struct {
	status int
	code   string
}

// sessionRouteTrigger is one request a session-scoped route is exercised with.
//
// body is a func because one route's body has to be BUILT (the gzipped tar
// fs/write decodes) and building it for every row would be waste.
type sessionRouteTrigger struct {
	name   string
	method string
	target func(sessionID string) string
	body   func(t *testing.T) []byte
	// header is set on the request when non-nil (fs/write needs x-cwd).
	header map[string]string
}

// sessionRoutes is every exec-like route under /v2/sandboxes/sessions/{sessionID},
// each with a request that is VALID apart from the session it names.
//
// The stop route is deliberately NOT one of them: its use case owns the epoch
// check (StopSession) rather than the adapter, so its contract is pinned
// separately (TestStopRefusalsFollowTheStateTable, TestStaleSessionIDOnStopIs410).
//
// A valid request is the point: each of these routes validates its body before
// it looks the session up, so an invalid one would answer 400 and the state
// table below would be tested against the wrong refusal. fs/write is the clearest
// case — it decodes the whole tar and returns 400 on a bad one before
// sessionLookup runs.
func sessionRoutes() []sessionRouteTrigger {
	tarball := func(t *testing.T) []byte {
		return buildTarGz(t, []tarEntry{{name: "f.txt", typ: tar.TypeReg, mode: 0o644, data: []byte("x")}})
	}
	return []sessionRouteTrigger{
		{"cmd", http.MethodPost,
			func(s string) string { return "/v2/sandboxes/sessions/" + s + "/cmd" },
			func(*testing.T) []byte { return []byte(`{"command":"true","args":[]}`) }, nil},
		{"stdin", http.MethodPost,
			func(s string) string { return "/v2/sandboxes/sessions/" + s + "/cmd/c1/stdin" },
			func(*testing.T) []byte { return []byte(`{}`) }, nil},
		{"cmd get", http.MethodGet,
			func(s string) string { return "/v2/sandboxes/sessions/" + s + "/cmd/c1?wait=true" },
			nil, nil},
		{"logs", http.MethodGet,
			func(s string) string { return "/v2/sandboxes/sessions/" + s + "/cmd/c1/logs" },
			nil, nil},
		{"fs write", http.MethodPost,
			func(s string) string { return "/v2/sandboxes/sessions/" + s + "/fs/write" },
			tarball, map[string]string{"x-cwd": "/vercel/sandbox"}},
		{"fs read", http.MethodPost,
			func(s string) string { return "/v2/sandboxes/sessions/" + s + "/fs/read" },
			func(*testing.T) []byte { return []byte(`{"path":"/x"}`) }, nil},
		{"fs mkdir", http.MethodPost,
			func(s string) string { return "/v2/sandboxes/sessions/" + s + "/fs/mkdir" },
			func(*testing.T) []byte { return []byte(`{"path":"/x"}`) }, nil},
	}
}

// doRoute issues one route trigger against h.
func doRoute(h *harness, t *testing.T, rt sessionRouteTrigger, sessionID string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	var body []byte
	if rt.body != nil {
		body = rt.body(t)
	}
	var r *http.Request
	if body == nil {
		r = httptest.NewRequest(rt.method, rt.target(sessionID), nil)
	} else {
		r = httptest.NewRequest(rt.method, rt.target(sessionID), bytes.NewReader(body))
	}
	if rt.method == http.MethodPost && body != nil && rt.header == nil {
		r.Header.Set("Content-Type", "application/json")
	}
	for k, v := range rt.header {
		r.Header.Set(k, v)
	}
	authed(r)
	h.srv.ServeHTTP(rec, r)
	return rec
}

// wiredHarness is a harness with the three channel ports a session route needs
// actually installed, so a refusal is proved by the ANSWER rather than by the
// route's 501 guard: an unbound route would refuse with not_implemented before
// it ever reached the session, and every row below would pass for the wrong
// reason.
func wiredHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.wireExec(&wireAgent{})
	h.srv.SetStdinWriter(&recordingStdin{}, h.machines)
	return h
}

// TestStaleSessionIDIs410OnEverySessionRoute: after a resume the sandbox serves
// a new epoch, and every session-scoped route must answer an id from the old
// epoch with the SAME answer — 410 sandbox_stopped.
//
// This is what stops a stale client's `exec` from hitting a live sandbox with a
// command meant for a killed one: without the epoch check the old id and the
// current id resolve to the same, running, sandbox.
//
// MUTATION: drop the epoch comparison (accept any epoch) → the command route
// answers 200 and every row here is red.
func TestStaleSessionIDIs410OnEverySessionRoute(t *testing.T) {
	for _, rt := range sessionRoutes() {
		t.Run(rt.name, func(t *testing.T) {
			h := wiredHarness(t)
			stale := h.servedThenStopped(t, "live")

			resumed, err := h.resumeUC.ResumeSandbox(context.Background(), app.ResumeCommand{
				ID: "live", DNS: []string{"203.0.113.9"},
			})
			if err != nil || !resumed.Resumed {
				t.Fatalf("resume: Resumed=%v err=%v", resumed.Resumed, err)
			}
			if resumed.Sandbox.CurrentSessionID() == stale {
				t.Fatalf("the resumed sandbox serves %q, the id that was already handed out", stale)
			}

			rec := doRoute(h, t, rt, stale)
			if rec.Code != http.StatusGone {
				t.Fatalf("%s with a stale id: status = %d, want 410; body %s",
					rt.name, rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != CodeSandboxStopped {
				t.Errorf("%s: error.code = %q, want %q", rt.name, code, CodeSandboxStopped)
			}
			checkControlSignalScoped(t, rt.name+" stale id", rec)
		})
	}
}

// TestSessionRefusalsFollowTheStateTable is the per-route state table for the
// states a resume refuses in.
//
// Pending and Booting share the Failed row's answer (409 sandbox_not_ready vs
// 409 sandbox_not_resumable are different CODES though), so they are asserted
// separately below through parkedSandbox.
//
// MUTATION: answer 410 for Stopped-without-preserved → the "stopped, discarded"
// row is red, and the invariant it protects (410 is only ever "resume me") is
// broken.
func TestSessionRefusalsFollowTheStateTable(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, h *harness) string
		want    refusal
	}{
		{
			name: "stopped, discarded",
			arrange: func(t *testing.T, h *harness) string {
				// A sandbox parked in Booting, stopped from there: the stop
				// has no Ready guest to preserve, so it discards the writable
				// and the sandbox is Stopped with nothing to resume.
				sb := parkedSandbox(t, h, "discarded", domain.StateBooting)
				if err := h.stopUC.StopSandbox(context.Background(), sb.ID()); err != nil {
					t.Fatalf("stop %q: %v", sb.ID(), err)
				}
				return sb.CurrentSessionID()
			},
			want: refusal{http.StatusConflict, CodeSandboxNotResumable},
		},
		{
			name: "failed",
			arrange: func(t *testing.T, h *harness) string {
				sb := parkedSandbox(t, h, "dead", domain.StateFailed)
				return sb.CurrentSessionID()
			},
			want: refusal{http.StatusConflict, CodeSandboxNotResumable},
		},
		{
			name: "stopping",
			arrange: func(t *testing.T, h *harness) string {
				return parkedSandbox(t, h, "halting", domain.StateStopping).CurrentSessionID()
			},
			want: refusal{http.StatusUnprocessableEntity, CodeSandboxStopping},
		},
		{
			name: "snapshotting",
			arrange: func(t *testing.T, h *harness) string {
				return parkedSandbox(t, h, "capturing", domain.StateSnapshotting).CurrentSessionID()
			},
			want: refusal{http.StatusUnprocessableEntity, CodeSandboxSnapshotting},
		},
		{
			name: "booting",
			arrange: func(t *testing.T, h *harness) string {
				return parkedSandbox(t, h, "starting", domain.StateBooting).CurrentSessionID()
			},
			want: refusal{http.StatusConflict, CodeSandboxNotReady},
		},
		{
			name: "pending",
			arrange: func(t *testing.T, h *harness) string {
				return parkedSandbox(t, h, "waiting", domain.StatePending).CurrentSessionID()
			},
			want: refusal{http.StatusConflict, CodeSandboxNotReady},
		},
	}

	for _, tc := range cases {
		for _, rt := range sessionRoutes() {
			t.Run(tc.name+"/"+rt.name, func(t *testing.T) {
				h := wiredHarness(t)
				sessionID := tc.arrange(t, h)

				rec := doRoute(h, t, rt, sessionID)
				if rec.Code != tc.want.status {
					t.Fatalf("%s in state %q: status = %d, want %d; body %s",
						rt.name, tc.name, rec.Code, tc.want.status, rec.Body.String())
				}
				if code := errorCode(t, rec); code != tc.want.code {
					t.Errorf("%s: error.code = %q, want %q", rt.name, code, tc.want.code)
				}
				checkControlSignalScoped(t, rt.name+" "+tc.name, rec)
			})
		}
	}
}

// TestStoppedPreservedSessionRouteIs410 is the "resume me" half of the table:
// a sandbox whose stop PRESERVED its disk answers a session request with 410
// sandbox_stopped, which is exactly what withResume retries.
func TestStoppedPreservedSessionRouteIs410(t *testing.T) {
	for _, rt := range sessionRoutes() {
		t.Run(rt.name, func(t *testing.T) {
			h := wiredHarness(t)
			sessionID := h.servedThenStopped(t, "kept")

			rec := doRoute(h, t, rt, sessionID)
			if rec.Code != http.StatusGone {
				t.Fatalf("%s on a preserved stop: status = %d, want 410; body %s",
					rt.name, rec.Code, rec.Body.String())
			}
			if code := errorCode(t, rec); code != CodeSandboxStopped {
				t.Errorf("%s: error.code = %q, want %q", rt.name, code, CodeSandboxStopped)
			}
		})
	}
}

// TestSessionIDParsingIsStrictOverTheWire: an id domain.ParseSessionID refuses
// names no sandbox — the same named 404 a never-created name gets.
//
// "sess_x_1" is the case that matters: SessionID never emits the bare epoch-1
// suffix, so accepting it would make one boot reachable under two names.
func TestSessionIDParsingIsStrictOverTheWire(t *testing.T) {
	for _, rt := range sessionRoutes() {
		for _, bad := range []string{"sess_x_1", "sess__2", "sess_x_02", "sess_x_+2", "notasession"} {
			t.Run(rt.name+"/"+bad, func(t *testing.T) {
				h := wiredHarness(t)
				rec := doRoute(h, t, rt, bad)
				if rec.Code != http.StatusNotFound {
					t.Fatalf("%q: status = %d, want 404; body %s", bad, rec.Code, rec.Body.String())
				}
				if code := errorCode(t, rec); code != CodeSandboxNotFound {
					t.Errorf("%q: error.code = %q, want %q", bad, code, CodeSandboxNotFound)
				}
			})
		}
	}
}

// TestSessionIDNamingAnotherSandboxIsRefused: "sess_a_2" is the second boot of
// "a", never the first boot of a sandbox called "a_2" (the '_' is not even a
// legal id character). An epoch-2 id before any resume names an epoch that has
// not happened.
func TestSessionIDNamingAnotherSandboxIsRefused(t *testing.T) {
	h := wiredHarness(t)
	h.create(t, "a")
	h.create(t, "b")

	rec := h.post(t, "/v2/sandboxes/sessions/sess_a_2/cmd", []byte(`{"command":"true"}`))
	if rec.Code != http.StatusGone {
		t.Fatalf("sess_a_2 before any resume: status = %d, want 410 (the sandbox has not "+
			"served that epoch); body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != CodeSandboxStopped {
		t.Errorf("error.code = %q, want %q", code, CodeSandboxStopped)
	}
}

// TestSessionIDResolvesToTheSandboxItsEpochBelongsTo proves the split is by
// SANDBOX ID and not by prefix-stripping: two sandboxes whose ids share a prefix
// must each address only themselves.
func TestSessionIDResolvesToTheSandboxItsEpochBelongsTo(t *testing.T) {
	h := wiredHarness(t)
	h.create(t, "abc")
	h.create(t, "abcd")

	rec := h.post(t, "/v2/sandboxes/sessions/sess_abcd/cmd", []byte(`{"command":"true","args":[]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("sess_abcd: status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	rec = h.post(t, "/v2/sandboxes/sessions/sess_abc/cmd", []byte(`{"command":"true","args":[]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("sess_abc: status = %d, want 200; body %s", rec.Code, rec.Body.String())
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
	var body SandboxAndSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Resumed == nil || !*body.Resumed {
		t.Fatalf("resumed = %v, want true: the client asked for a resume and got one", body.Resumed)
	}
	wantID := domain.SessionID("r1", 2)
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
	if body.Session.Cwd != defaultCwd {
		t.Errorf("session.cwd = %q, want the recorded %q", body.Session.Cwd, defaultCwd)
	}
}

// TestGetResumeOnReadyIsA200NoOp: a resume of a running sandbox is not an error
// — it answers resumed:false and the SAME session id, because that is what
// withResume expects when the 410 it was answering has already been dealt with
// by someone else.
func TestGetResumeOnReadyIsA200NoOp(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "already")

	rec := h.get(t, "/v2/sandboxes/already?resume=true")
	if rec.Code != http.StatusOK {
		t.Fatalf("resume on running: status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var body SandboxAndSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Resumed == nil || *body.Resumed {
		t.Fatalf("resumed = %v, want false: nothing was booted", body.Resumed)
	}
	if body.Session.ID != created.Session.ID {
		t.Errorf("session.id = %q, want the unchanged %q", body.Session.ID, created.Session.ID)
	}
}

// TestGetResumeNeverAnswers410 is the binding rule for the resume route: it IS
// the resume, so no state may produce a 410 (withResume would retry its own
// answer forever).
//
// MUTATION: map app.ErrSandboxNotResumable to CodeSandboxStopped → the rows are
// red and the failure names the loop.
func TestGetResumeNeverAnswers410(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, h *harness) string
		want    refusal
	}{
		{
			name: "stopped, discarded",
			arrange: func(t *testing.T, h *harness) string {
				sb := parkedSandbox(t, h, "discarded", domain.StateBooting)
				if err := h.stopUC.StopSandbox(context.Background(), sb.ID()); err != nil {
					t.Fatalf("stop %q: %v", sb.ID(), err)
				}
				return sb.ID()
			},
			want: refusal{http.StatusConflict, CodeSandboxNotResumable},
		},
		{
			name: "failed",
			arrange: func(t *testing.T, h *harness) string {
				return parkedSandbox(t, h, "dead", domain.StateFailed).ID()
			},
			want: refusal{http.StatusConflict, CodeSandboxNotResumable},
		},
		{
			name: "stopping",
			arrange: func(t *testing.T, h *harness) string {
				return parkedSandbox(t, h, "halting", domain.StateStopping).ID()
			},
			want: refusal{http.StatusUnprocessableEntity, CodeSandboxStopping},
		},
		{
			name: "snapshotting",
			arrange: func(t *testing.T, h *harness) string {
				return parkedSandbox(t, h, "capturing", domain.StateSnapshotting).ID()
			},
			want: refusal{http.StatusUnprocessableEntity, CodeSandboxSnapshotting},
		},
		{
			name: "booting",
			arrange: func(t *testing.T, h *harness) string {
				return parkedSandbox(t, h, "starting", domain.StateBooting).ID()
			},
			want: refusal{http.StatusConflict, CodeSandboxNotReady},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			name := tc.arrange(t, h)

			rec := h.get(t, "/v2/sandboxes/"+name+"?resume=true")
			if rec.Code == http.StatusGone {
				t.Fatalf("?resume=true answered 410: withResume would retry its own answer "+
					"forever; body %s", rec.Body.String())
			}
			if rec.Code != tc.want.status {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.want.status, rec.Body.String())
			}
			if code := errorCode(t, rec); code != tc.want.code {
				t.Errorf("error.code = %q, want %q", code, tc.want.code)
			}
			checkControlSignalScoped(t, "resume "+tc.name, rec)
		})
	}
}

// TestGetResumeUnknownSandboxIs404: the getOrCreate signal is preserved on the
// resume path, so an unknown name is still "create one".
func TestGetResumeUnknownSandboxIs404(t *testing.T) {
	h := newHarness(t)
	rec := h.get(t, "/v2/sandboxes/nope?resume=true")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != CodeSandboxNotFound {
		t.Errorf("error.code = %q, want %q", code, CodeSandboxNotFound)
	}
}

// TestGetResumeUnwiredIs501: a server built without a resume use case answers a
// typed 501 on the one request that needs it, exactly as the stop and command
// routes do. It must NOT answer 200 with the pre-resume body (a client would
// believe it resumed) and must not answer 500.
func TestGetResumeUnwiredIs501(t *testing.T) {
	h := newHarness(t)
	h.servedThenStopped(t, "u")

	bare := NewSandboxServer(h.createUC, h.repo, h.imageMap, ServerOptions{AuthToken: testToken})
	bare.SetCommandRunner(h.runUC)
	bare.SetStopRunner(h.stopUC)
	bare.SetDNS([]string{"203.0.113.9"})

	rec := doOn(t, bare, http.MethodGet, "/v2/sandboxes/u?resume=true", nil)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != CodeNotImplemented {
		t.Errorf("error.code = %q, want %q", code, CodeNotImplemented)
	}
	// The plain read is unaffected: only the resume path needs the use case.
	rec = doOn(t, bare, http.MethodGet, "/v2/sandboxes/u", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("plain GET on an unwired-resume server: status = %d, want 200; body %s",
			rec.Code, rec.Body.String())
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
			return parkedSandbox(t, h, "dead", domain.StateFailed).ID()
		}, wireFailed},
		{"snapshotting", func(t *testing.T, h *harness) string {
			return parkedSandbox(t, h, "capturing", domain.StateSnapshotting).ID()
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
			var body SandboxAndSessionResponse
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
	if _, err := h.resumeUC.ResumeSandbox(context.Background(), app.ResumeCommand{
		ID: "s", DNS: []string{"203.0.113.9"},
	}); err != nil {
		t.Fatalf("resume: %v", err)
	}

	rec := h.post(t, "/v2/sandboxes/sessions/"+stale+"/stop", nil)
	if rec.Code != http.StatusGone {
		t.Fatalf("stale stop: status = %d, want 410; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != CodeSandboxStopped {
		t.Errorf("error.code = %q, want %q", code, CodeSandboxStopped)
	}
	// The live sandbox survived the stale stop.
	if live := h.statusOf(t, "s"); live != wireRunning {
		t.Errorf("the running sandbox is %q after a stale stop, want running", live)
	}
}

// TestStopRefusalsFollowTheStateTable: the stop route's transient refusals are
// the session routes', because the 409/422 there is the SAME signal — an
// operation already in flight.
func TestStopRefusalsFollowTheStateTable(t *testing.T) {
	cases := []struct {
		state domain.State
		want  refusal
	}{
		{domain.StateStopping, refusal{http.StatusUnprocessableEntity, CodeSandboxStopping}},
		{domain.StateSnapshotting, refusal{http.StatusUnprocessableEntity, CodeSandboxSnapshotting}},
	}
	for _, tc := range cases {
		t.Run(tc.state.String(), func(t *testing.T) {
			h := newHarness(t)
			sb := parkedSandbox(t, h, "busy", tc.state)

			rec := h.post(t, "/v2/sandboxes/sessions/"+sb.CurrentSessionID()+"/stop", nil)
			if rec.Code != tc.want.status {
				t.Fatalf("stop on %v: status = %d, want %d; body %s",
					tc.state, rec.Code, tc.want.status, rec.Body.String())
			}
			if code := errorCode(t, rec); code != tc.want.code {
				t.Errorf("error.code = %q, want %q", code, tc.want.code)
			}
			checkControlSignalScoped(t, "stop "+tc.state.String(), rec)
		})
	}
}

// TestStopProcessSurvivedIsA409: a stop whose VMM would not die is a CONFLICT —
// the sandbox still exists and something is holding it — answered with
// sandbox_not_ready, never a 500 (the daemon is fine; the box is busy) and never
// a 410 (the sandbox did not go away).
//
// This is the one mapping the spec left to the implementer; the choice is
// recorded on stopError in handlers_sandbox.go.
func TestStopProcessSurvivedIsA409(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "stuck")
	h.runtime.FailStop(errors.New("vmm still running"))

	rec := h.post(t, "/v2/sandboxes/sessions/"+created.Session.ID+"/stop", nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != CodeSandboxNotReady {
		t.Errorf("error.code = %q, want %q", code, CodeSandboxNotReady)
	}
	checkControlSignalScoped(t, "stop, process survived", rec)
}

// TestCreateConflictAndNoResolver: the two create refusals the design names,
// asserted at the HTTP layer rather than assumed from the sentinel mapping.
func TestCreateConflictAndNoResolver(t *testing.T) {
	t.Run("duplicate name", func(t *testing.T) {
		h := newHarness(t)
		h.create(t, "taken")
		rec := h.post(t, "/v3/sandboxes", createBody("taken"))
		if rec.Code != http.StatusConflict {
			t.Fatalf("duplicate: status = %d, want 409; body %s", rec.Code, rec.Body.String())
		}
		if code := errorCode(t, rec); code != CodeSandboxExists {
			t.Errorf("error.code = %q, want %q", code, CodeSandboxExists)
		}
	})
	t.Run("no resolver", func(t *testing.T) {
		h := newHarness(t)
		// A server that never had SetDNS called: the use case refuses before
		// anything boots, and that is the client's error to fix.
		bare := NewSandboxServer(h.createUC, h.repo, h.imageMap, ServerOptions{AuthToken: testToken})
		rec := doOn(t, bare, http.MethodPost, "/v3/sandboxes",
			reqBody{ProjectID: "prj_x", Image: "alpine:3.20", Ports: []int{}}.raw(t))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("no resolver: status = %d, want 400; body %s", rec.Code, rec.Body.String())
		}
		if code := errorCode(t, rec); code != CodeBadRequest {
			t.Errorf("error.code = %q, want %q", code, CodeBadRequest)
		}
	})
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

// --- helpers ---------------------------------------------------------------

// parkedSandbox installs a sandbox in st, without booting anything, and puts it
// in the repo so a route can address it.
//
// Stopping, Snapshotting and Failed are unreachable through create/stop: a real
// stop passes straight through the first two, and a create that fails does not
// leave an aggregate. They are the states a CONCURRENT request observes, and the
// one honest way to produce them is to place the aggregate there.
//
// It starts from a FRESH aggregate (Pending) rather than reusing whatever
// h.create left behind, so each call owns its own name and cannot collide with
// an existing sandbox in the repo.
func parkedSandbox(t *testing.T, h *harness, name string, st domain.State) *domain.Sandbox {
	t.Helper()
	sb := newSandbox(t, name)
	if err := parkAt(sb, st); err != nil {
		t.Fatalf("park %q at %v: %v", name, st, err)
	}
	h.repo.Put(sb)
	return sb
}

// newSandbox builds an aggregate in Pending with no side effects.
func newSandbox(t *testing.T, name string) *domain.Sandbox {
	t.Helper()
	ref, err := domain.ParseImageRef("vercel/sandbox/universal:latest")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}
	sb, err := domain.NewSandbox(name, ref, 256, 1)
	if err != nil {
		t.Fatalf("NewSandbox(%q): %v", name, err)
	}
	return sb
}

// parkAt walks sb along the transition table to st, so an illegal placement
// fails loudly instead of silently leaving the aggregate somewhere else.
func parkAt(sb *domain.Sandbox, st domain.State) error {
	if sb.State() == st {
		return nil
	}
	switch st {
	case domain.StatePending:
		return nil
	case domain.StateBooting:
		return sb.Advance(domain.StateBooting)
	case domain.StateReady:
		if err := sb.Advance(domain.StateBooting); err != nil {
			return err
		}
		return sb.Advance(domain.StateReady)
	case domain.StateFailed:
		return sb.Advance(domain.StateFailed)
	case domain.StateStopping, domain.StateSnapshotting:
		if err := sb.Advance(domain.StateBooting); err != nil {
			return err
		}
		if err := sb.Advance(domain.StateReady); err != nil {
			return err
		}
		return sb.Advance(st)
	}
	return nil
}

// statusOf reads the status a plain GET reports for name.
func (h *harness) statusOf(t *testing.T, name string) string {
	t.Helper()
	rec := h.get(t, "/v2/sandboxes/"+name)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %q: status = %d; body %s", name, rec.Code, rec.Body.String())
	}
	var body SandboxAndSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("GET %q: unmarshal: %v", name, err)
	}
	return body.Sandbox.Status
}

// doOn issues one AUTHENTICATED request against an arbitrary server, which is
// how a test reaches a server built with one wiring decision different from the
// harness's.
func doOn(t *testing.T, srv *Server, method, target string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == nil {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	authed(r)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, r)
	return rec
}
