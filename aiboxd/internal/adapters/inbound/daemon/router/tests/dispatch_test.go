package tests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/router"
)

const testToken = "test-token-not-a-jwt"

func authed(r *http.Request) *http.Request {
	r.Header.Set("Authorization", "Bearer "+testToken)
	return r
}

func assertEnvelope(t *testing.T, label string, rec *httptest.ResponseRecorder) {
	t.Helper()
	var body struct {
		Error *httpx.ErrorBody `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s: body %s is not JSON: %v", label, rec.Body.String(), err)
	}
	if body.Error == nil || body.Error.Code == "" || body.Error.Message == "" {
		t.Errorf("%s: body %s is not the error envelope with code and message", label, rec.Body.String())
	}
}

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
// TestFsWriteWithoutAChannelIsTyped501 in daemon/tests/fs_unwired_test.go and
// TestStdinRouteIsBoundAndItsUnsetBranchIs501 in daemon/tests/cmd_stdin_handler_test.go) —
// so the dispatcher's behaviour for an unbound row is tested against a row built
// for the purpose rather than borrowed from a production one that may later be
// wired.
func TestKnownUnsupportedRouteIs501(t *testing.T) {
	// A row in the table with no handler: what routes() looked like for every
	// unserved route before this increment.
	unbound := router.Route[struct{}]{
		Method:  http.MethodPost,
		Pattern: "/v2/sandboxes/sessions/{sessionID}/nonesuch",
	}
	if unbound.Status() != http.StatusNotImplemented {
		t.Fatalf("an unbound route reports status %d, want 501; the dispatcher's unserved branch "+
			"is what keeps \"known but refused\" from looking like \"wrong URL\"", unbound.Status())
	}

	ok := router.Route[struct{}]{
		Method:  http.MethodGet,
		Pattern: "/v2/sandboxes/{name}",
		Bind: func(*struct{}) httpx.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
				w.WriteHeader(http.StatusOK)
				return nil
			}
		},
	}
	srv := router.New([]router.Route[struct{}]{unbound, ok}, &struct{}{}, testToken)

	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, authed(httptest.NewRequest(
		unbound.Method, "/v2/sandboxes/sessions/sb_sessionID/nonesuch", nil)))
	if rec.Code != http.StatusNotImplemented {
		t.Errorf("%s %s: status = %d, want 501", unbound.Method, unbound.Pattern, rec.Code)
	}
	assertEnvelope(t, unbound.Method+" "+unbound.Pattern, rec)
	if got := rec.Body.String(); !strings.Contains(got, "not_implemented") {
		t.Errorf("%s %s: body %s does not carry the not_implemented code", unbound.Method, unbound.Pattern, got)
	}

	// The distinguishing pair: a path that exists, with a method it does not
	// serve, is a 405 — not the 501 of a known-but-unserved route, and not the
	// 404 of an unknown URL.
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, authed(httptest.NewRequest(http.MethodDelete, "/v2/sandboxes/sb_1", nil)))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE on a GET-only path: status = %d, want 405", rec.Code)
	}
	assertEnvelope(t, "DELETE /v2/sandboxes/{name}", rec)
}

// TestPathParamsMatch asserts the dispatcher captures the sandbox name, session
// id and command id from the patterns the SDK requests (capture.jsonl:3,15,23).
func TestPathParamsMatch(t *testing.T) {
	cases := []struct {
		pattern string
		path    string
		want    httpx.Params
	}{
		{"/v2/sandboxes/{name}", "/v2/sandboxes/golden-sandbox", httpx.Params{"name": "golden-sandbox"}},
		{"/v2/sandboxes/sessions/{sessionID}/cmd", "/v2/sandboxes/sessions/sess_golden/cmd", httpx.Params{"sessionID": "sess_golden"}},
		{"/v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}/stdin", "/v2/sandboxes/sessions/sess_golden/cmd/cmd_detached/stdin", httpx.Params{"sessionID": "sess_golden", "cmdID": "cmd_detached"}},
	}
	for _, tc := range cases {
		p, ok := router.MatchPath(strings.Split(strings.Trim(tc.pattern, "/"), "/"), tc.path)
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
		if _, ok := router.MatchPath(strings.Split(strings.Trim(tc.pattern, "/"), "/"), tc.path); ok {
			t.Errorf("%s unexpectedly matches %s", tc.pattern, tc.path)
		}
	}
}
