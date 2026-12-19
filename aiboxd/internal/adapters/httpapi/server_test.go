package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// sdkDist is the pinned @vercel/sandbox 5.4.0 build, the authority this package
// mirrors. It lives outside the Go module, in the conformance fixture tree.
var sdkDist = filepath.Join("..", "..", "..", "..", "conformance", "node_modules",
	"@vercel", "sandbox", "dist")

// --- routing ---------------------------------------------------------------

// TestUnknownRouteIs404JSON: a URL we have never heard of is a 404 with the
// error envelope. This is the "the URL is wrong" case.
func TestUnknownRouteIs404JSON(t *testing.T) {
	for _, tc := range []struct {
		method, target string
	}{
		{http.MethodGet, "/v2/nope"},
		{http.MethodGet, "/"},
		{http.MethodPost, "/v3/sandbox"},            // singular: a typo, not a route
		{http.MethodGet, "/v2/sandboxes/a/b/c/d/e"}, // deeper than any registered path
	} {
		rec := serve(t, tc.method, tc.target)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: status = %d, want 404", tc.method, tc.target, rec.Code)
		}
		assertEnvelope(t, tc.method+" "+tc.target, rec)
		if got := rec.Body.String(); !strings.Contains(got, "not_found") {
			t.Errorf("%s %s: body %s does not carry the not_found code", tc.method, tc.target, got)
		}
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
// TestStdinRouteIsBoundAndItsUnsetBranchIs501 and fs_write_unwired_test.go) —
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

// routeRequest issues the request that exercises rt: the pattern with a
// well-formed stand-in for each parameter, and a body for the methods that take
// one. Without a body a POST route fails at decode ("unexpected end of JSON
// input"), which is an error too — but not the one the route's own logic
// produces, so it would prove less.
func routeRequest(t *testing.T, srv *Server, rt route) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	var req *http.Request
	target := fillParams(rt.pattern)
	if rt.method == http.MethodPost {
		req = httptest.NewRequest(rt.method, target, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(rt.method, target, nil)
	}
	authed(req)
	srv.ServeHTTP(rec, req)
	return rec
}

// TestErrorEnvelopeMatchesTheSDKsParser reads the pinned SDK from
// conformance/node_modules and asserts the key path we emit is the one it
// reads. A clean checkout has no node_modules; there the test explains why it
// is not running rather than failing or passing silently.
func TestErrorEnvelopeMatchesTheSDKsParser(t *testing.T) {
	const baseClient = "api-client/base-client.js"
	if _, err := os.Stat(filepath.Join(sdkDist, baseClient)); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stat pinned SDK %s: %v", baseClient, err)
		}
		t.Skip("pinned @vercel/sandbox dist is absent (clean checkout has no conformance/node_modules); " +
			"the envelope is asserted against the shape verified at base-client.js:103 in this test's doc comment instead")
	}

	src, err := os.ReadFile(filepath.Join(sdkDist, baseClient))
	if err != nil {
		t.Fatalf("read %s: %v", baseClient, err)
	}
	// base-client.js:103 — the validator the SDK parses an error body with.
	const def = "const ErrorResponseBody = z.object({ error: z.object({ message: z.string() }) })"
	if !bytes.Contains(src, []byte(def)) {
		t.Fatalf("pinned SDK does not declare the error validator as expected: %q not found in %s; "+
			"the envelope this package emits may no longer match", def, baseClient)
	}

	rec := serve(t, http.MethodGet, "/v2/nope")
	var body struct {
		Error   map[string]any   `json:"error"`
		Code    *json.RawMessage `json:"code"`
		Message *json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %s is not JSON: %v", rec.Body.String(), err)
	}
	envelope := body.Error
	if envelope == nil {
		t.Fatalf("body %s has no error key; the SDK reads json.error.message", rec.Body.String())
	}
	if _, ok := envelope["message"].(string); !ok {
		t.Fatalf("error.message = %#v, want a string; the SDK's validator requires it", envelope["message"])
	}

	// The envelope must be NESTED. sandbox.js:42,45,48 and pipe-stdin.js:95
	// match on error.code, so a flat {code,message} body is read as "no code"
	// by every one of them and a generic 404 must not be mistaken for a control
	// signal.
	if body.Code != nil || body.Message != nil {
		t.Errorf("body %s has top-level code/message keys; the SDK reads error.code / error.message only", rec.Body.String())
	}
}

// TestHTTPAPIImportsNoAdapter parses this package's own source and asserts it
// imports only the standard library plus app, domain and ports. The HTTP layer
// must not reach into an adapter: it talks to the use cases, not to kata or
// fake.
func TestHTTPAPIImportsNoAdapter(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no Go files found; the guard would pass on nothing")
	}
	fset := token.NewFileSet()
	nonTest := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		nonTest++
		f, err := parser.ParseFile(fset, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, spec := range f.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("%s: unquote %s: %v", name, spec.Path.Value, err)
			}
			if okImport(path) {
				continue
			}
			t.Errorf("%s:%d imports %q; allowed: the standard library, %v",
				name, fset.Position(spec.Pos()).Line, path, approvedImports)
		}
	}
	if nonTest == 0 {
		t.Fatal("no non-test files found; the guard would pass on nothing")
	}
}

// --- helpers ---------------------------------------------------------------

// TestDecodeJSONRejectsUnknownFields: a body carrying a field we do not model is
// an error, not a silent drop. This is stricter than the real API; the reason
// is in decodeJSON's comment.
func TestDecodeJSONRejectsUnknownFields(t *testing.T) {
	type known struct {
		Path string `json:"path"`
	}

	var ok known
	if err := decodeJSON(strings.NewReader(`{"path":"/tmp/x"}`), &ok); err != nil {
		t.Errorf("known field rejected: %v", err)
	}
	if ok.Path != "/tmp/x" {
		t.Errorf("path = %q, want /tmp/x", ok.Path)
	}

	err := decodeJSON(strings.NewReader(`{"path":"/tmp/x","dropped":true}`), &known{})
	if err == nil {
		t.Fatal("unknown field accepted; a silently dropped parameter is the failure this guards")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Err.Code != CodeBadRequest {
		t.Errorf("unknown-field error = %v, want a %s envelope", err, CodeBadRequest)
	}

	// An empty body is valid: POST .../stop sends content-length 0
	// (capture.jsonl:21), which must not become a 400.
	if err := decodeJSON(strings.NewReader(""), &known{}); err != nil {
		t.Errorf("empty body rejected: %v", err)
	}

	// Two JSON values in one body is trailing data, not two requests.
	if err := decodeJSON(strings.NewReader(`{"path":"/a"}{"path":"/b"}`), &known{}); err == nil {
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

// newTestServer is the server under test: real use cases over the in-memory
// fakes, so the assertions are about what a client receives.
func newTestServer(t *testing.T) *Server {
	t.Helper()
	return newHarness(t).srv
}

func serve(t *testing.T, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	newTestServer(t).ServeHTTP(rec, authed(httptest.NewRequest(method, target, nil)))
	return rec
}

// fillParams substitutes a well-formed stand-in for every path parameter, so a
// pattern can be exercised as a request target.
func fillParams(pattern string) string {
	var b strings.Builder
	for i := 0; i < len(pattern); i++ {
		if pattern[i] != '{' {
			b.WriteByte(pattern[i])
			continue
		}
		end := strings.IndexByte(pattern[i:], '}')
		if end < 0 {
			b.WriteString(pattern[i:])
			break
		}
		name := pattern[i+1 : i+end]
		b.WriteString("sb_" + name)
		// i is left pointing at the closing brace; the loop's i++ then moves
		// past it, so the next character written is the one after '}'.
		i += end
	}
	return b.String()
}

func renderDisagreement(t *testing.T, rt route) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	writeError(rec, &DisagreementError{Pattern: rt.pattern, Registered: rt.method, Request: http.MethodPatch})
	return rec
}

// assertEnvelope checks the one shape every error must have: a JSON
// content-type, and a non-empty error.code plus error.message. It must not
// consume the body: callers assert on it afterwards.
func assertEnvelope(t *testing.T, where string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("%s: content-type = %q, want application/json", where, got)
	}
	raw := rec.Body.Bytes()
	var body struct {
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("%s: body %s is not the error envelope: %v", where, raw, err)
	}
	if body.Error == nil {
		t.Fatalf("%s: body %s has no error object", where, raw)
	}
	if body.Error.Code == "" {
		t.Errorf("%s: error.code is empty in %s", where, raw)
	}
	if body.Error.Message == "" {
		t.Errorf("%s: error.message is empty in %s", where, raw)
	}
}
