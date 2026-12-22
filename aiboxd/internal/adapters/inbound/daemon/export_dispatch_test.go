package daemon

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestKnownUnsupportedRouteIs501: a route that exists in the path table but has
// no implementation must answer 501, never fall through to the generic 404.
// "We know this route and refuse it" is a different answer from "this URL is
// wrong", and the whole point of the split is that they can never be confused.
//
// 501 is chosen deliberately: with-retry.js:34-51 retries 429 and every 5xx, so
// an unsupported route costs three requests — loudly, which is what an
// unimplemented route should cost.
//
// THE TABLE IS SYNTHETIC, and that is a change: every route is now BOUND to a
// handler, so a walk of the real table finds nothing to assert and the guard
// would pass vacuously (which is exactly what it refuses to do below). The 501
// path itself still exists and still matters — it is what a bound route answers
// when its dependency is unwired (an unset writer answers a typed 501, see
// TestStdinRouteIsBoundAndItsUnsetBranchIs501 and TestFsWriteWithoutAChannelIsTyped501
// in export_fs_test.go) —
// so the dispatcher's behaviour for an unbound row is tested against a row built
// for the purpose rather than borrowed from a production one that may later be
// wired.
func TestKnownUnsupportedRouteIs501(t *testing.T) {
	// A row in the table with no handler: what routes() looked like for every
	// unserved route before this increment.
	unbound := route{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/nonesuch"}
	if unbound.status() != http.StatusNotImplemented {
		t.Fatalf("an unbound route reports status %d, want 501; the dispatcher's unserved branch "+
			"is what keeps \"known but refused\" from looking like \"wrong URL\"", unbound.status())
	}

	srv := newTestServer(t)
	srv.table = append(append([]route(nil), srv.table...), unbound)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, authed(httptest.NewRequest(unbound.method, "/v2/sandboxes/sessions/sb_sessionID/nonesuch", nil)))
	if rec.Code != http.StatusNotImplemented {
		t.Errorf("%s %s: status = %d, want 501", unbound.method, unbound.pattern, rec.Code)
	}
	assertEnvelope(t, unbound.method+" "+unbound.pattern, rec)
	if got := rec.Body.String(); !strings.Contains(got, "not_implemented") {
		t.Errorf("%s %s: body %s does not carry the not_implemented code", unbound.method, unbound.pattern, got)
	}

	// The distinguishing pair: a path that exists, with a method it does not
	// serve, is a 405 — not the 501 of a known-but-unserved route, and not the
	// 404 of an unknown URL.
	rec = serve(t, http.MethodDelete, "/v2/sandboxes/sb_1")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE on a GET-only path: status = %d, want 405", rec.Code)
	}
	assertEnvelope(t, "DELETE /v2/sandboxes/{name}", rec)
}

// TestEveryErrorBodyHasCodeAndMessage walks every registered route with a
// request that triggers an error, and asserts the envelope on each. No handler
// may invent its own shape: every error leaves through writeError.
//
// A route whose handler SUCCEEDS on this request is not an error case and is
// skipped by that route only: GET /v2/sandboxes answers 200 with an empty list
// (capture.jsonl:26), which is a correct success, not a missing envelope.
func TestEveryErrorBodyHasCodeAndMessage(t *testing.T) {
	if len(routes()) == 0 {
		t.Fatal("route table is empty")
	}
	srv := newTestServer(t)
	// DisagreementError is the one error the dispatcher can be handed that is
	// not produced by a handler; it must render too.
	for _, rt := range srv.table {
		rec := routeRequest(t, srv, rt)
		if rec.Code < 400 {
			// Only the list route answers successfully to an empty request.
			if rt.pattern != "/v2/sandboxes" {
				t.Errorf("%s %s: status = %d, want an error status", rt.method, rt.pattern, rec.Code)
			}
			continue
		}
		assertEnvelope(t, rt.method+" "+rt.pattern, rec)
		assertEnvelope(t, rt.method+" "+rt.pattern, renderDisagreement(t, rt))
	}
}

// TestDecodeJSONRejectsUnknownFields: a body carrying a field we do not model is
// an error, not a silent drop. This is stricter than the real API; the reason
// is in decodeJSON's comment.
func TestDecodeJSONRejectsUnknownFields(t *testing.T) {
	type known struct {
		Path string `json:"path"`
	}

	var ok known
	if err := httpx.DecodeJSON(strings.NewReader(`{"path":"/tmp/x"}`), &ok); err != nil {
		t.Errorf("known field rejected: %v", err)
	}
	if ok.Path != "/tmp/x" {
		t.Errorf("path = %q, want /tmp/x", ok.Path)
	}

	err := httpx.DecodeJSON(strings.NewReader(`{"path":"/tmp/x","dropped":true}`), &known{})
	if err == nil {
		t.Fatal("unknown field accepted; a silently dropped parameter is the failure this guards")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Err.Code != CodeBadRequest {
		t.Errorf("unknown-field error = %v, want a %s envelope", err, CodeBadRequest)
	}

	// An empty body is valid: POST .../stop sends content-length 0
	// (capture.jsonl:21), which must not become a 400.
	if err := httpx.DecodeJSON(strings.NewReader(""), &known{}); err != nil {
		t.Errorf("empty body rejected: %v", err)
	}

	// Two JSON values in one body is trailing data, not two requests.
	if err := httpx.DecodeJSON(strings.NewReader(`{"path":"/a"}{"path":"/b"}`), &known{}); err == nil {
		t.Error("trailing JSON value accepted")
	}
}

// TestPathParamsMatch asserts the dispatcher captures the sandbox name, session
// id and command id from the patterns the SDK requests (capture.jsonl:3,15,23).
func TestPathParamsMatch(t *testing.T) {
	cases := []struct {
		pattern string
		path    string
		want    Params
	}{
		{"/v2/sandboxes/{name}", "/v2/sandboxes/golden-sandbox", Params{"name": "golden-sandbox"}},
		{"/v2/sandboxes/sessions/{sessionID}/cmd", "/v2/sandboxes/sessions/sess_golden/cmd", Params{"sessionID": "sess_golden"}},
		{"/v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}/stdin", "/v2/sandboxes/sessions/sess_golden/cmd/cmd_detached/stdin", Params{"sessionID": "sess_golden", "cmdID": "cmd_detached"}},
	}
	for _, tc := range cases {
		p, ok := matchPath(strings.Split(strings.Trim(tc.pattern, "/"), "/"), tc.path)
		if !ok {
			t.Errorf("%s does not match %s", tc.pattern, tc.path)
			continue
		}
		for name, want := range tc.want {
			if p[name] != want {
				t.Errorf("%s on %s: %s = %q, want %q", tc.pattern, tc.path, name, p[name], want)
			}
		}
	}

	// Non-matches: wrong length, a literal that differs, an empty param.
	for _, tc := range []struct{ pattern, path string }{
		{"/v2/sandboxes/{name}", "/v2/sandboxes/a/b"},
		{"/v2/sandboxes/{name}", "/v2/sandboxes"},
		{"/v2/sandboxes/sessions/{sessionID}/cmd", "/v2/sandboxes/sessions//cmd"},
		{"/v2/sandboxes/sessions/{sessionID}/stop", "/v2/sandboxes/sessions/x/stdout"},
	} {
		if _, ok := matchPath(strings.Split(strings.Trim(tc.pattern, "/"), "/"), tc.path); ok {
			t.Errorf("%s unexpectedly matches %s", tc.pattern, tc.path)
		}
	}
}
