package tests

import (
	"aiboxd/internal/adapters/inbound/daemon"

	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sdkDist is the pinned @vercel/sandbox 5.4.0 build, the authority this package
// mirrors. It lives outside the Go module, in the conformance fixture tree.
var sdkDist = filepath.Join("..", "..", "..", "..", "..", "..", "conformance", "node_modules",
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

// --- helpers ---------------------------------------------------------------

// newTestServer is the server under test: real use cases over the in-memory
// fakes, so the assertions are about what a client receives.
func newTestServer(t *testing.T) *daemon.Server {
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
