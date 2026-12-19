package httpapi

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aiboxd/internal/app"
	"aiboxd/internal/domain"
)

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
		{CodeSandboxStopped, http.StatusGone},
		{CodeSnapshotNotFound, http.StatusGone},
		{CodeSandboxStopping, http.StatusUnprocessableEntity},
		{CodeSandboxSnapshotting, http.StatusUnprocessableEntity},
		{CodeSandboxNotResumable, http.StatusConflict},
		{CodeSandboxNotReady, http.StatusConflict},
		{CodeSandboxExists, http.StatusConflict},
		{CodeCommandNotFinished, http.StatusConflict},
		{CodeGuestCommandFailed, http.StatusConflict},
		// Unchanged neighbours, asserted so a re-shuffle of the switch cannot
		// move them silently.
		{CodeSandboxNotFound, http.StatusNotFound},
		{CodeCommandStdinUnavailable, http.StatusBadRequest},
		{CodeUnauthorized, http.StatusUnauthorized},
		{CodeSandboxCapacityExhausted, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		if got := statusForCode(tc.code); got != tc.want {
			t.Errorf("statusForCode(%q) = %d, want %d", tc.code, got, tc.want)
		}
	}
}

// resumeSignalCodes is the SDK's control-signal set for a RESUME, i.e. what
// withResume treats as "the sandbox went away, boot it again" — plus the two
// 422 codes it retries on. It is the allowed 410/422 set: any other code on a
// 410/422 is a status the client cannot act on.
var resumeSignalCodes = map[string]bool{
	CodeSandboxStopped:      true,
	CodeSnapshotNotFound:    true,
	CodeSandboxStopping:     true,
	CodeSandboxSnapshotting: true,
}

// TestErrorEnvelopeForGoneAnd422: the body is the SDK's nested shape with the
// code intact, for both statuses, and the 409 neighbours keep theirs. This is
// the wire half of TestStatusForCodeResumeSignals.
func TestErrorEnvelopeForGoneAnd422(t *testing.T) {
	cases := []struct {
		code string
		want int
	}{
		{CodeSandboxStopped, http.StatusGone},
		{CodeSnapshotNotFound, http.StatusGone},
		{CodeSandboxStopping, http.StatusUnprocessableEntity},
		{CodeSandboxSnapshotting, http.StatusUnprocessableEntity},
		{CodeSandboxNotResumable, http.StatusConflict},
		{CodeSandboxExists, http.StatusConflict},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			rec := httptest.NewRecorder()
			writeError(rec, errorf(tc.code, "why %s", tc.code))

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
			var body ErrorBody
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
		{"no route", http.MethodGet, "/v2/nowhere", nil},
	}

	// Every registered route must be exercised, so the invariant is total.
	covered := map[string]bool{}
	for _, tr := range triggers {
		for _, rt := range routes() {
			if _, ok := matchPath(rt.segments(), tr.target); ok && rt.method == tr.method {
				covered[rt.method+" "+rt.pattern] = true
			}
		}
	}
	for _, rt := range routes() {
		if !covered[rt.method+" "+rt.pattern] {
			t.Errorf("no trigger exercises %s %s", rt.method, rt.pattern)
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
			parkedSandbox(t, h, "dead", domain.StateFailed)
			parkedSandbox(t, h, "halting", domain.StateStopping)
			parkedSandbox(t, h, "capturing", domain.StateSnapshotting)
			parkedSandbox(t, h, "starting", domain.StateBooting)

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

// fsWriteTrigger is a minimal VALID gzipped tar, so an fs/write request reaches
// sessionLookup rather than answering 400 on the archive first.
func fsWriteTrigger(t *testing.T) []byte {
	t.Helper()
	return buildTarGz(t, []tarEntry{{name: "f.txt", typ: tar.TypeReg, mode: 0o644, data: []byte("x")}})
}

// checkControlSignalScoped is the one-line form of the invariant: a 410 or a
// 422 must carry a code the SDK actually acts on, and a 409 must not carry one
// of the resume codes (which would mean a code is on the wrong status).
func checkControlSignalScoped(t *testing.T, where string, rec *httptest.ResponseRecorder) {
	t.Helper()
	switch rec.Code {
	case http.StatusGone, http.StatusUnprocessableEntity:
		var env APIError
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("%s: %d body %s is not the error envelope: %v", where, rec.Code, rec.Body.String(), err)
		}
		if !resumeSignalCodes[env.Err.Code] {
			t.Fatalf("%s: %d carries code %q, which is not a resume signal (allowed: %v)",
				where, rec.Code, env.Err.Code, resumeSignalCodes)
		}
	}
	if rec.Code == http.StatusConflict {
		var env APIError
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err == nil && resumeSignalCodes[env.Err.Code] {
			t.Fatalf("%s: 409 carries resume code %q; resume signals belong on 410/422", where, env.Err.Code)
		}
	}
}

// TestResumeRouteEmitsNoGone is the resume route's half of the invariant,
// asserted as a TABLE rather than left to the walk above: the route that IS the
// resume must never answer 410, whatever the sandbox's state.
//
// This is stated separately because it is the one rule withResume depends on and
// a misplaced sentinel mapping — app.ErrSandboxNotResumable on CodeSandboxStopped
// — would still satisfy "410 carries a resume code" in the walk while making
// every refused resume retry forever.
func TestResumeRouteEmitsNoGone(t *testing.T) {
	states := []domain.State{
		domain.StatePending, domain.StateBooting, domain.StateReady,
		domain.StateStopping, domain.StateStopped, domain.StateFailed,
		domain.StateSnapshotting,
	}
	for _, st := range states {
		t.Run(st.String(), func(t *testing.T) {
			h := newHarness(t)
			name := "probe"
			if st == domain.StateStopped {
				// The one state a real create/stop can leave behind.
				h.servedThenStopped(t, name)
			} else {
				parkedSandbox(t, h, name, st)
			}
			rec := h.get(t, "/v2/sandboxes/"+name+"?resume=true")
			if rec.Code == http.StatusGone {
				t.Fatalf("%v: ?resume=true answered 410; withResume would retry its own answer", st)
			}
		})
	}
}

// TestAppSentinelsExist keeps the mapping and the sentinels in step: each app
// sentinel the adapter maps must exist and wrap nothing by accident, so a
// handler can errors.Is against it.
func TestAppSentinelsExist(t *testing.T) {
	for _, err := range []error{
		app.ErrSandboxStopping,
		app.ErrSandboxSnapshotting,
		app.ErrSandboxNotResumable,
		app.ErrSnapshotNotFound,
		app.ErrSandboxExists,
	} {
		if err == nil {
			t.Errorf("a resume sentinel is nil")
			continue
		}
		if errors.Unwrap(err) != nil {
			t.Errorf("%v wraps another error; a sentinel must be a leaf", err)
		}
	}
}
