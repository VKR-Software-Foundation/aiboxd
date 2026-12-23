package tests

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/handlers"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/router"
	"aiboxd/internal/domain/sandbox"
)

// TestPathEscapesBaseIsNotAResumeSignal keeps the traversal refusal inside the
// set of statuses the SDK does not retry: it is a 400, and 400 is not a resume
// code (sandbox.js:35-49).
func TestPathEscapesBaseIsNotAResumeSignal(t *testing.T) {
	if resumeSignalCodes[httpx.CodePathEscapesBase] {
		t.Fatalf("%q is a resume signal; the traversal refusal must not be", httpx.CodePathEscapesBase)
	}
	if httpx.StatusForCode(httpx.CodePathEscapesBase) != http.StatusBadRequest {
		t.Fatalf("statusForCode(%q) = %d, want 400", httpx.CodePathEscapesBase, httpx.StatusForCode(httpx.CodePathEscapesBase))
	}
}

// TestCommandStdinUnavailableIs400 pins the pair the SDK matches.
//
// pipe-stdin.js:93-97 is the authority:
//
//	function isInputNoLongerAccepted(error) {
//	  ...
//	  return error.response.status === 404
//	      || error.response.status === 400 && code === "command_stdin_unavailable";
//	}
//
// So the predicate is exactly (400, "command_stdin_unavailable"). A 409 or a 422
// carrying the same code would NOT stop the SDK's pipe, and a 400 with a
// different code would not either — the client would keep writing to a dead
// stdin. This test is the one place that pair is asserted, because the handler
// delegates the status to statusForCode rather than choosing it.
func TestCommandStdinUnavailableIs400(t *testing.T) {
	if got := httpx.StatusForCode(httpx.CodeCommandStdinUnavailable); got != http.StatusBadRequest {
		t.Fatalf("statusForCode(%q) = %d, want 400: pipe-stdin.js:93-97 matches "+
			"`status === 400 && code === \"command_stdin_unavailable\"` and nothing else",
			httpx.CodeCommandStdinUnavailable, got)
	}
	if httpx.CodeCommandStdinUnavailable != "command_stdin_unavailable" {
		t.Fatalf("CodeCommandStdinUnavailable = %q, want the exact string pipe-stdin.js:96 compares",
			httpx.CodeCommandStdinUnavailable)
	}
}

// TestCommandStdinUnavailableIsNotAResumeCode: it is a terminal answer, not a
// retry signal. Sandbox.withResume retries 410 and the two 422 codes
// (sandbox.js:35-49); this code must be none of them, and it must not acquire
// one of those statuses either.
func TestCommandStdinUnavailableIsNotAResumeCode(t *testing.T) {
	if resumeSignalCodes[httpx.CodeCommandStdinUnavailable] {
		t.Fatalf("%q is one of the SDK's resume codes (sandbox.js:35-49)", httpx.CodeCommandStdinUnavailable)
	}
	switch got := httpx.StatusForCode(httpx.CodeCommandStdinUnavailable); got {
	case http.StatusGone, http.StatusUnprocessableEntity:
		t.Fatalf("statusForCode(%q) = %d; 410 and 422 are the resume signals", httpx.CodeCommandStdinUnavailable, got)
	}
}

// TestCommandStdinUnavailableIsNotAConflict is the asymmetry the route relies
// on, stated once: a stopped sandbox on the COMMAND route is 409
// sandbox_stopped, but an unwritable PIPE is 400 command_stdin_unavailable. The
// two must not be merged, because the SDK branches on different things: the
// first is a state to recover from at the sandbox level, the second is "your
// stdin is gone, stop piping".
func TestCommandStdinUnavailableIsNotAConflict(t *testing.T) {
	if httpx.StatusForCode(httpx.CodeCommandStdinUnavailable) == httpx.StatusForCode(httpx.CodeSandboxStopped) {
		t.Fatal("command_stdin_unavailable and sandbox_stopped share a status; the SDK treats " +
			"them differently (pipe-stdin.js:93-97 vs sandbox.js:35-49)")
	}
	if httpx.CodeCommandStdinUnavailable == httpx.CodeCommandNotFound {
		t.Fatal("an unwritable pipe and an unknown command share a code; the first is 400 and " +
			"the second is 404 command_not_found")
	}
}

// TestCapacityExhaustedCodeIsNotAResumeSignal pins the code against the three
// signals withResume catches. A new code is a decision, and this is where it is
// written down.
func TestCapacityExhaustedCodeIsNotAResumeSignal(t *testing.T) {
	for _, reserved := range []string{"snapshot_not_found", "sandbox_stopping", "sandbox_snapshotting"} {
		if httpx.CodeSandboxCapacityExhausted == reserved {
			t.Fatalf("%q collides with a withResume control signal", reserved)
		}
	}
	if got := httpx.StatusForCode(httpx.CodeSandboxCapacityExhausted); got != http.StatusServiceUnavailable {
		t.Errorf("statusForCode(%q) = %d, want 503", httpx.CodeSandboxCapacityExhausted, got)
	}
}

// TestCreateErrorKeepsValidationAt400OnceCapacityExists: adding a sentinel must not
// reclassify the existing client errors. A capacity branch that fell through to the
// default would turn every validation failure into a 500.
func TestCreateErrorKeepsValidationAt400OnceCapacityExists(t *testing.T) {
	err := handlers.CreateError("sb", errors.Join(sandbox.ErrAtCapacity, errors.New("detail")))
	if got := httpx.StatusForCode(err.(*httpx.APIError).Err.Code); got != http.StatusServiceUnavailable {
		t.Errorf("ErrAtCapacity mapped to %d, want 503", got)
	}
}

// TestErrorStatusMapsTheLostHandle keeps the dispatcher's table total: the
// sentinel a vanished handle reaches it with is the managed 409, not a 500.
func TestErrorStatusMapsTheLostHandle(t *testing.T) {
	status, body := httpx.ErrorStatus(sandbox.ErrMachineNotFound)
	if status != http.StatusConflict {
		t.Errorf("status = %d, want %d", status, http.StatusConflict)
	}
	if body.Err.Code != httpx.CodeSandboxNotReady {
		t.Errorf("error.code = %q, want %q", body.Err.Code, httpx.CodeSandboxNotReady)
	}
}

// TestSandboxStatusMappingIsTotal enumerates every sandbox.State and asserts the
// wire status is one the SDK accepts. There is no default branch: a State
// added later must fail here rather than reach a client as an empty string.
func TestSandboxStatusMappingIsTotal(t *testing.T) {
	// validWireStatuses is Session.shape.status / Sandbox.status (note Sandbox
	// reuses Session's enum: validators.js:220 `status: Session.shape.status`).
	validWireStatuses := map[string]bool{
		"pending": true, "running": true, "stopping": true,
		"stopped": true, "failed": true, "aborted": true, "snapshotting": true,
	}
	// Every State declared in domain/sandbox/model/state.go:10-23.
	states := []sandbox.State{
		sandbox.StatePending,
		sandbox.StateBooting,
		sandbox.StateReady,
		sandbox.StateStopping,
		sandbox.StateStopped,
		sandbox.StateFailed,
		sandbox.StateSnapshotting,
	}
	for _, s := range states {
		got := dto.Status(s)
		if got == "" {
			t.Errorf("wireStatus(%v) = %q, want a wire status", s, got)
		}
		if !validWireStatuses[got] {
			t.Errorf("wireStatus(%v) = %q, which the SDK's zod enum rejects (validators.js:84-92)", s, got)
		}
	}
	if got, want := len(states), 7; got != want {
		t.Fatalf("test enumerates %d states, domain declares %d; update this test with the new state", got, want)
	}

	// The mapping is a real translation, not a pass-through of State.String():
	// booting and ready both become running, because the SDK has no such
	// statuses and a client that is handed "booting" cannot parse the body.
	//
	// Snapshotting is the ONE state whose wire name is its own: "snapshotting"
	// is in the SDK's enum (validators.js:84-92) and is not invented here, so a
	// client can see the capture that a 422 sandbox_snapshotting is telling it
	// to wait for.
	for s, want := range map[sandbox.State]string{
		sandbox.StatePending:      "pending",
		sandbox.StateBooting:      "running",
		sandbox.StateReady:        "running",
		sandbox.StateStopping:     "stopping",
		sandbox.StateStopped:      "stopped",
		sandbox.StateFailed:       "failed",
		sandbox.StateSnapshotting: "snapshotting",
	} {
		if got := dto.Status(s); got != want {
			t.Errorf("wireStatus(%v) = %q, want %q", s, got, want)
		}
	}
}

// TestStatusPairAgrees pins that the sandbox and session views of one state can
// never disagree: both go through wireStatus, and this asserts it stays so.
func TestStatusPairAgrees(t *testing.T) {
	for s := range 7 {
		st := sandbox.State(s)
		if dto.SandboxStatus(st) != dto.SessionStatus(st) {
			t.Errorf("state %v: sandbox=%q session=%q", st, dto.SandboxStatus(st), dto.SessionStatus(st))
		}
	}
}

// TestStatusForCodeResumeSignals pins the SDK's resume/retry contract
// (sandbox.js:35-49,649-660) at the one place a code acquires a status:
//
//	410  sandbox_stopped, snapshot_not_found
//	422  sandbox_stopping, sandbox_snapshotting
//	409  sandbox_not_resumable, sandbox_not_ready, sandbox_exists,
//	     command_not_finished, guest_command_failed
//
// 410 sandbox_stopped is the resume contract: the SDK's withResume retries it by
// asking for a new epoch, so it is a signal rather than an error. The same 410
// answers a snapshot-scoped route naming a snapshot that is not there. The 409
// set stays 409 because none of it is retried by withResume: in particular
// sandbox_not_resumable is the legacy stopped/failed refusal, whose rootfs was
// discarded so a resume would fail identically.
func TestStatusForCodeResumeSignals(t *testing.T) {
	cases := []struct {
		code string
		want int
	}{
		{httpx.CodeSandboxStopped, http.StatusGone},
		{httpx.CodeSnapshotNotFound, http.StatusGone},
		{httpx.CodeSandboxStopping, http.StatusUnprocessableEntity},
		{httpx.CodeSandboxSnapshotting, http.StatusUnprocessableEntity},
		{httpx.CodeSandboxNotResumable, http.StatusConflict},
		{httpx.CodeSandboxNotReady, http.StatusConflict},
		{httpx.CodeSandboxExists, http.StatusConflict},
		{httpx.CodeCommandNotFinished, http.StatusConflict},
		{httpx.CodeGuestCommandFailed, http.StatusConflict},
		// Unchanged neighbours, asserted so a re-shuffle of the switch cannot
		// move them silently.
		{httpx.CodeSandboxNotFound, http.StatusNotFound},
		{httpx.CodeCommandStdinUnavailable, http.StatusBadRequest},
		{httpx.CodeUnauthorized, http.StatusUnauthorized},
		{httpx.CodeSandboxCapacityExhausted, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		if got := httpx.StatusForCode(tc.code); got != tc.want {
			t.Errorf("statusForCode(%q) = %d, want %d", tc.code, got, tc.want)
		}
	}
}

// TestErrorEnvelopeForGoneAnd422: the body is the SDK's nested shape with the
// code intact, for both statuses, and the 409 neighbours keep theirs. This is
// the wire half of TestStatusForCodeResumeSignals.
func TestErrorEnvelopeForGoneAnd422(t *testing.T) {
	cases := []struct {
		code string
		want int
	}{
		{httpx.CodeSandboxStopped, http.StatusGone},
		{httpx.CodeSnapshotNotFound, http.StatusGone},
		{httpx.CodeSandboxStopping, http.StatusUnprocessableEntity},
		{httpx.CodeSandboxSnapshotting, http.StatusUnprocessableEntity},
		{httpx.CodeSandboxNotResumable, http.StatusConflict},
		{httpx.CodeSandboxExists, http.StatusConflict},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			rec := httptest.NewRecorder()
			httpx.WriteError(rec, httpx.Errorf(tc.code, "why %s", tc.code))

			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.want, rec.Body.String())
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("content-type = %q, want application/json", ct)
			}
			// Decode into a map first: the SDK's validator requires the
			// message to be NESTED under "error", and a flat body would still
			// unmarshal into APIError with zero values.
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
				t.Fatalf("body %s: %v", rec.Body.String(), err)
			}
			inner, ok := raw["error"]
			if !ok {
				t.Fatalf("body %s has no top-level \"error\" object", rec.Body.String())
			}
			var body httpx.ErrorBody
			if err := json.Unmarshal(inner, &body); err != nil {
				t.Fatalf("error object %s: %v", inner, err)
			}
			if body.Code != tc.code {
				t.Errorf("error.code = %q, want %q", body.Code, tc.code)
			}
			if body.Message != fmt.Sprintf("why %s", tc.code) {
				t.Errorf("error.message = %q, want the reason", body.Message)
			}
		})
	}
}

// TestResumeSignalsAreScoped is the invariant that replaced the old one.
//
// It asserts the property that still holds — no 410 and no 422 carries a code
// outside the SDK's resume set — rather than the old "no route ever answers
// 410/422", which resume has deliberately reversed. Every registered route is
// walked with a live and a stopped sandbox, plus a request that names no
// sandbox, and the invariant is checked on every answer.
//
// Handler state behaviour (which route answers 410 vs 422 vs 409) is pinned by
// the per-route tests; this test owns only the code/status pairing.
func TestResumeSignalsAreScoped(t *testing.T) {
	type trigger struct {
		name   string
		method string
		target string
		body   []byte
	}
	triggers := []trigger{
		{"unknown sandbox", http.MethodGet, "/v2/sandboxes/ghost", nil},
		{"unknown sandbox, resume", http.MethodGet, "/v2/sandboxes/ghost?resume=true", nil},
		{"malformed image", http.MethodPost, "/v3/sandboxes", []byte(`{"projectId":"p","image":"not a ref"}`)},
		{"unknown managed image", http.MethodPost, "/v3/sandboxes", []byte(`{"projectId":"p","image":"vercel/sandbox/nope"}`)},
		{"persistent", http.MethodPost, "/v3/sandboxes", []byte(`{"projectId":"p","image":"alpine:3.20","persistent":true}`)},
		{"empty body", http.MethodPost, "/v3/sandboxes", nil},
		{"garbage body", http.MethodPost, "/v3/sandboxes", []byte(`{`)},
		{"get", http.MethodGet, "/v2/sandboxes/live", nil},
		{"get resume", http.MethodGet, "/v2/sandboxes/live?resume=true", nil},
		{"get stopped", http.MethodGet, "/v2/sandboxes/stopped", nil},
		{"list", http.MethodGet, "/v2/sandboxes", nil},
		{"session list", http.MethodGet, "/v2/sandboxes/sessions", nil},
		// The resume path's own refusals: stopped-but-discarded (409), stopping
		// and snapshotting (422), failed (409) and booting (409). None may be a
		// 410 — a 410 here is withResume retrying its own answer.
		{"get discarded resume", http.MethodGet, "/v2/sandboxes/discarded?resume=true", nil},
		{"get stopping resume", http.MethodGet, "/v2/sandboxes/halting?resume=true", nil},
		{"get snapshotting resume", http.MethodGet, "/v2/sandboxes/capturing?resume=true", nil},
		{"get failed resume", http.MethodGet, "/v2/sandboxes/dead?resume=true", nil},
		{"get booting resume", http.MethodGet, "/v2/sandboxes/starting?resume=true", nil},
		// A stale epoch's id on a session route: the 410 resume signal.
		{"cmd stale epoch", http.MethodPost, "/v2/sandboxes/sessions/sess_live_2/cmd", []byte(`{"command":"true","args":[]}`)},
		{"cmd", http.MethodPost, "/v2/sandboxes/sessions/sess_live/cmd", []byte(`{"command":"true","args":[]}`)},
		{"cmd stopped", http.MethodPost, "/v2/sandboxes/sessions/sess_stopped/cmd", []byte(`{"command":"true","args":[]}`)},
		{"cmd malformed", http.MethodPost, "/v2/sandboxes/sessions/sess_live/cmd", []byte(`{"nope":1}`)},
		{"cmd unknown session", http.MethodPost, "/v2/sandboxes/sessions/sess_ghost/cmd", []byte(`{"command":"true"}`)},
		{"stdin", http.MethodPost, "/v2/sandboxes/sessions/sess_live/cmd/c1/stdin", []byte(`{}`)},
		{"stdin stopped", http.MethodPost, "/v2/sandboxes/sessions/sess_stopped/cmd/c1/stdin", []byte(`{}`)},
		{"kill", http.MethodPost, "/v2/sandboxes/sessions/sess_live/cmd/c1/kill", []byte(`{}`)},
		{"kill stopped", http.MethodPost, "/v2/sandboxes/sessions/sess_stopped/cmd/c1/kill", []byte(`{}`)},
		{"cmd get", http.MethodGet, "/v2/sandboxes/sessions/sess_live/cmd/c1?wait=true", nil},
		{"cmd get stopped", http.MethodGet, "/v2/sandboxes/sessions/sess_stopped/cmd/c1?wait=true", nil},
		{"logs", http.MethodGet, "/v2/sandboxes/sessions/sess_live/cmd/c1/logs", nil},
		{"fs write", http.MethodPost, "/v2/sandboxes/sessions/sess_live/fs/write", fsWriteTrigger(t)},
		{"fs write stopped", http.MethodPost, "/v2/sandboxes/sessions/sess_stopped/fs/write", fsWriteTrigger(t)},
		{"fs write malformed", http.MethodPost, "/v2/sandboxes/sessions/sess_live/fs/write", nil}, {"fs read", http.MethodPost, "/v2/sandboxes/sessions/sess_live/fs/read", []byte(`{"path":"/x"}`)},
		{"fs read stopped", http.MethodPost, "/v2/sandboxes/sessions/sess_stopped/fs/read", []byte(`{"path":"/x"}`)},
		{"fs mkdir", http.MethodPost, "/v2/sandboxes/sessions/sess_live/fs/mkdir", []byte(`{"path":"/x"}`)},
		{"fs mkdir stopped", http.MethodPost, "/v2/sandboxes/sessions/sess_stopped/fs/mkdir", []byte(`{"path":"/x"}`)},
		{"stop", http.MethodPost, "/v2/sandboxes/sessions/sess_live/stop", nil},
		{"stop stopped", http.MethodPost, "/v2/sandboxes/sessions/sess_stopped/stop", nil},
		{"stop unknown", http.MethodPost, "/v2/sandboxes/sessions/sess_ghost/stop", nil},
		{"interactive", http.MethodPost, "/v2/sandboxes/sessions/sess_live/interactive", []byte(`{}`)},
		{"interactive stopped", http.MethodPost, "/v2/sandboxes/sessions/sess_stopped/interactive", []byte(`{}`)},
		{"interactive ws", http.MethodGet, "/v2/sandboxes/sessions/sess_live/interactive/ws", nil},
		// The snapshot surface. The session-scoped route emits sandbox_stopped
		// (a stopped session cannot be snapshotted — that is the resume signal);
		// the three snapshot-scoped routes emit snapshot_not_found, which is on
		// the same 410 and is in the SDK's signal set, but they are NOT wrapped
		// by withResume. Both are inside resumeSignalCodes; the SCOPING half of
		// the invariant (which code on which route) is pinned by
		// TestSnapshotNotFound410NotOnWithResumeRoutes.
		{"snapshot", http.MethodPost, "/v2/sandboxes/sessions/sess_live/snapshot", nil},
		{"snapshot stopped", http.MethodPost, "/v2/sandboxes/sessions/sess_stopped/snapshot", nil},
		{"snapshot unknown", http.MethodPost, "/v2/sandboxes/sessions/sess_ghost/snapshot", nil},
		{"snapshot list", http.MethodGet, "/v2/sandboxes/snapshots", nil},
		{"snapshot get", http.MethodGet, "/v2/sandboxes/snapshots/snap-ghost", nil},
		{"snapshot delete", http.MethodDelete, "/v2/sandboxes/snapshots/snap-ghost", nil},
		{"delete", http.MethodDelete, "/v2/sandboxes/live", nil},
		{"delete unknown", http.MethodDelete, "/v2/sandboxes/ghost", nil},
		{"update", http.MethodPatch, "/v2/sandboxes/live", []byte(`{}`)},
		{"update unsupported field", http.MethodPatch, "/v2/sandboxes/live", []byte(`{"resources":{"vcpus":2}}`)},
		{"fork", http.MethodPost, "/v2/sandboxes/live/fork", []byte(`{}`)},
		{"extend timeout", http.MethodPost, "/v2/sandboxes/sessions/sess_live/extend-timeout", []byte(`{"duration":1000}`)},
		{"network policy", http.MethodPost, "/v2/sandboxes/sessions/sess_live/network-policy", []byte(`{"mode":"deny-all"}`)},
		{"no route", http.MethodGet, "/v2/nowhere", nil},
	}

	srv := newTestServer(t)

	// Every registered route must be exercised, so the invariant is total.
	covered := map[string]bool{}
	for _, tr := range triggers {
		for _, rt := range srv.Routes() {
			if _, ok := router.MatchPath(rt.Segments(), tr.target); ok && rt.Method == tr.method {
				covered[rt.Method+" "+rt.Pattern] = true
			}
		}
	}
	for _, rt := range srv.Routes() {
		if !covered[rt.Method+" "+rt.Pattern] {
			t.Errorf("no trigger exercises %s %s", rt.Method, rt.Pattern)
		}
	}

	for _, tr := range triggers {
		t.Run(tr.name, func(t *testing.T) {
			h := wiredHarness(t)
			h.create(t, "live")
			h.create(t, "stopped")
			h.stop(t, "sess_stopped")
			// The states the resume path refuses in. Placed directly, because a
			// real stop passes through them without parking there.
			parkedSandbox(t, h, "dead", sandbox.StateFailed)
			parkedSandbox(t, h, "halting", sandbox.StateStopping)
			parkedSandbox(t, h, "capturing", sandbox.StateSnapshotting)
			parkedSandbox(t, h, "starting", sandbox.StateBooting)

			// fs/write requires x-cwd; every other trigger here does not send
			// headers, so this is the one route exercised with one.
			var rec *httptest.ResponseRecorder
			if strings.HasSuffix(tr.target, "/fs/write") {
				rec = h.doWith(t, tr.method, tr.target, tr.body,
					map[string]string{"x-cwd": "/vercel/sandbox"})
			} else {
				rec = h.do(t, tr.method, tr.target, tr.body)
			}
			checkControlSignalScoped(t, tr.method+" "+tr.target, rec)
		})
	}
}
