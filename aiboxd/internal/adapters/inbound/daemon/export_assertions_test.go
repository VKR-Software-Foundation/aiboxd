package daemon

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"bytes"
	"encoding/json"
	"errors"
	"go/token"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// pos renders a source position for an error message.
func pos(fset *token.FileSet, p token.Pos) string {
	return fset.Position(p).String()
}

// imageMapPath is the shipped table, next to the package.
const imageMapPath = "imagemap.json"

// sdkConstants is the pinned SDK's constants.d.ts, the source of the managed
// image name set. It is the union at constants.d.ts:7 and is re-read here so
// the table cannot silently drift from it.
const sdkConstants = "constants.d.ts"

// statusOf is the status the client would see, via the one mapping in
// httpx.StatusForCode, not a second table in the test.
func statusOf(t *testing.T, err error) int {
	t.Helper()
	return httpx.StatusForCode(codeOf(t, err))
}

// codeOf is the error's code, failing when it is not an *APIError: every error on
// this path must be one, so a bare error here is the defect.
func codeOf(t *testing.T, err error) string {
	t.Helper()
	var apiErr *httpx.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("error %v is not an *httpx.APIError", err)
	}
	return apiErr.Err.Code
}

// bodyFor is the request body a route needs to get past its own decoding, so a
// 401 is not confused with a 400. An empty body is correct for every route that
// takes none (the stop route sends content-length 0, capture.jsonl:21).
func bodyFor(rt route) []byte {
	if rt.method != http.MethodPost {
		return nil
	}
	switch rt.pattern {
	case "/v3/sandboxes":
		return []byte(`{"projectId":"prj_x","image":"vercel/sandbox/universal:latest"}`)
	case "/v2/sandboxes/sessions/{sessionID}/fs/read",
		"/v2/sandboxes/sessions/{sessionID}/fs/mkdir":
		return []byte(`{"path":"/x"}`)
	default:
		return []byte(`{}`)
	}
}

// assertNoSideEffect is the one place "nothing ran" is checked: no adapter was
// touched, no sandbox was registered, and no view was written.
func assertNoSideEffect(t *testing.T, h *harness, where string) {
	t.Helper()
	if calls := h.rec.Calls(); len(calls) != 0 {
		t.Errorf("%s: the fakes recorded %v; the request was refused after dispatch, "+
			"so a handler had already reached the ports", where, calls)
	}
	if ids := h.repo.IDs(); len(ids) != 0 {
		t.Errorf("%s: the repo holds %v; a refused request must not create a sandbox", where, ids)
	}
	if n := len(h.srv.deps.Views.All()); n != 0 {
		t.Errorf("%s: the view store holds %d records; a refused request must not write one", where, n)
	}
	if n := len(h.runtime.Specs()); n != 0 {
		t.Errorf("%s: the runtime booted %d machines; a refused request must not boot one", where, n)
	}
	if n := len(h.artifacts.Materialized()); n != 0 {
		t.Errorf("%s: the artifact store materialized %d images", where, n)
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

func renderDisagreement(t *testing.T, rt route) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	httpx.WriteError(rec, &DisagreementError{Pattern: rt.pattern, Registered: rt.method, Request: http.MethodPatch})
	return rec
}

func errorBody(t *testing.T, rec *httptest.ResponseRecorder) ErrorBody {
	t.Helper()
	var body APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %s is not the error envelope: %v", rec.Body.String(), err)
	}
	return body.Err
}

func errorMessage(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	return errorBody(t, rec).Message
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	return errorBody(t, rec).Code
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

// sdkDist is the pinned @vercel/sandbox 5.4.0 build, the authority this package
// mirrors. It lives outside the Go module, in the conformance fixture tree.
//
// This copy is one directory closer to the module root than the black-box
// package (internal/adapters/inbound/daemon vs internal/adapters/inbound/daemon/tests), so it
// climbs five levels, not six.
var sdkDist = filepath.Join("..", "..", "..", "..", "..", "conformance", "node_modules",
	"@vercel", "sandbox", "dist")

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

func topLevelKeys(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	// A json.Decoder over the body preserves the object's key ORDER, which a
	// map does not: "exactly these keys" must not hide a field-order change,
	// because the DTO order is what the golden fixtures pin.
	dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
	tok, err := dec.Token()
	if err != nil {
		t.Fatalf("body %s is not JSON: %v", rec.Body.String(), err)
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		t.Fatalf("body %s is not a JSON object", rec.Body.String())
	}
	var keys []string
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			t.Fatalf("body %s: %v", rec.Body.String(), err)
		}
		key, ok := keyTok.(string)
		if !ok {
			t.Fatalf("body %s: key %v is not a string", rec.Body.String(), keyTok)
		}
		keys = append(keys, key)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatalf("body %s: value for %q: %v", rec.Body.String(), key, err)
		}
	}
	return keys
}

func topLevelKeysContaining(t *testing.T, rec *httptest.ResponseRecorder, sub string) (string, bool) {
	t.Helper()
	for _, k := range topLevelKeys(t, rec) {
		if strings.Contains(strings.ToLower(k), sub) {
			return k, true
		}
	}
	return "", false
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
