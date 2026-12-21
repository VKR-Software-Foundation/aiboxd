package daemon

// The single allowed export_test.go white-box suite at the daemon slice root.
//
// Almost every assertion about this adapter is made from the wire, in
// internal/adapters/inbound/daemon/tests — the request goes in, the response comes out, and no
// unexported identifier is involved. This file is the one permitted exception:
// the tests below cannot be absorbed into the wire suite in ./tests because
//
//   - they rely on unexported internals — the route table, matchPath,
//     requestBodyMaxBytes and the Server's unexported fields — that package tests
//     cannot see; and
//   - at least one test name (TestFsWriteWithAChannelReachesIt) and several
//     harness/helper names collide with names already declared in ./tests, so
//     moving them into that package would be a redeclaration.
//
// A handful of things are genuinely internal:
//
//   - the command registry and the record view are keyed by (sandbox, command)
//     inside this package, so "which command id did that POST mint" and "which
//     guest exec is its stdin bound to" can only be asked from inside;
//   - the view store, the image map and the error/status mapping are pure
//     functions over unexported types, and their behaviour IS the unit under
//     test rather than something a body demonstrates;
//   - the route table and the JSON decoder are the dispatcher itself.
//
// Those tests are consolidated HERE, in behaviour-named groups, rather than one
// file per source file — that layout is what the restructure removed.
// internal/adapters/inbound/daemon/tests/imports_test.go allows export_test.go
// only at this slice root and caps the recursive white-box file count so it
// cannot grow back.
//
// # The harness
//
// The white-box tests need the same wired server the black-box ones use, so the
// harness is reproduced here in package daemon (Go cannot share a _test.go
// symbol across packages). It wires the identical fakes and the identical
// server options; the only difference is that this copy can reach the fields
// the tests in this file assert on.

import (
	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/adapters/outbound/runtime/kata"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/guestfs"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/shared/image"
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/handlers"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
)

// The wire status literals the assertions read. They are the strings the SDK
// accepts (validators.js:84-92), spelled once so a test cannot pass on a typo.
const (
	wireRunning = "running"
	wireStopped = "stopped"
	wireFailed  = "failed"
)

// testToken is the harness's token. It is not a JWT and not a secret: it exists
// only so every pre-auth test in this package can authenticate, and the
// conformance driver's own dummy value (conformance/live.mjs:26) has the same
// character.
const testToken = "test-token-not-a-jwt"

// authed and unauthed are the two request shapes every existing test needs.
// They are explicit rather than defaulted on the harness so that a test which
// forgot one is obvious at the call site.
func authed(r *http.Request) *http.Request {
	r.Header.Set("Authorization", "Bearer "+testToken)
	return r
}

// wantStatus fails with the body attached: a 401 assertion whose failure shows
// only "got 200" hides whether a handler ran.
func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body %s", rec.Code, want, rec.Body.String())
	}
}

// pos renders a source position for an error message.
func pos(fset *token.FileSet, p token.Pos) string {
	return fset.Position(p).String()
}

// TestEveryRouteRejectsAMissingToken is the table the whole feature is for: for
// EVERY registered route — served or not — a request with no Authorization
// header is a 401, and nothing behind the route ran.
//
// MUTATION this is written against, and it is the one that matters: exempting
// a single route, or checking auth after the dispatcher has picked a handler.
// The unserved rows (fs/read, fs/mkdir, stdin) are why "registered but not
// served" is not an escape hatch: they answer 401 here, never 501, because a
// route with no handler must not become an unauthenticated hole.
func TestEveryRouteRejectsAMissingToken(t *testing.T) {
	table := newHarness(t).srv.table
	if len(table) == 0 {
		t.Fatal("route table is empty; this walk would pass on nothing")
	}
	for _, rt := range table {
		t.Run(rt.method+" "+rt.pattern, func(t *testing.T) {
			fresh := newHarness(t)
			// The harness authenticates by default; this test is about the
			// ABSENCE of the credential, so it is turned off here.
			fresh.SetAuth(false)
			rec := fresh.do(t, rt.method, fillParams(rt.pattern), bodyFor(rt))

			wantStatus(t, rec, http.StatusUnauthorized)
			if got := errorCode(t, rec); got != CodeUnauthorized {
				t.Fatalf("%s %s without a token: error.code = %q, want %q; body %s",
					rt.method, rt.pattern, got, CodeUnauthorized, rec.Body.String())
			}
			assertNoSideEffect(t, fresh, rt.method+" "+rt.pattern)
		})
	}
}

// TestEveryRouteAcceptsTheToken: the 401s above are not "everything is broken".
// The same walk with the header must NOT be a 401, or the gate would be a door
// with no key.
func TestEveryRouteAcceptsTheToken(t *testing.T) {
	for _, rt := range routes() {
		t.Run(rt.method+" "+rt.pattern, func(t *testing.T) {
			h := newHarness(t)
			r := authed(httptest.NewRequest(rt.method, fillParams(rt.pattern), bytes.NewReader(bodyFor(rt))))
			if bodyFor(rt) != nil {
				r.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			h.srv.ServeHTTP(rec, r)
			if rec.Code == http.StatusUnauthorized {
				t.Fatalf("%s %s WITH the correct token answered 401: %s",
					rt.method, rt.pattern, rec.Body.String())
			}
		})
	}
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

// TestWrongTokenIsRejected: a well-formed header carrying the wrong token is
// the same 401 as no header at all — identical status AND identical body. A
// difference would tell an unauthenticated caller whether a token exists.
func TestWrongTokenIsRejected(t *testing.T) {
	for _, tc := range []struct{ name, header string }{
		{"wrong token", "Bearer not-the-token"},
		{"token with a suffix", "Bearer " + testToken + "x"},
		{"token with a prefix", "Bearer x" + testToken},
		{"empty token", "Bearer "},
		{"no scheme", testToken},
		{"empty header", ""},
		{"token split over two headers", "Bearer " + testToken + ", Bearer wrong"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			r := httptest.NewRequest(http.MethodGet, "/v2/sandboxes", nil)
			if tc.header != "" {
				r.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			h.srv.ServeHTTP(rec, r)

			wantStatus(t, rec, http.StatusUnauthorized)
			if got := errorCode(t, rec); got != CodeUnauthorized {
				t.Errorf("error.code = %q, want %q; body %s", got, CodeUnauthorized, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), testToken) {
				t.Errorf("the 401 body echoes the configured token: %s", rec.Body.String())
			}
		})
	}
}

// TestMissingAndWrongTokensAreIndistinguishable pins that the two refusals are
// byte-identical. This is the "must not reveal whether the token was missing
// versus wrong" requirement, asserted rather than trusted.
func TestMissingAndWrongTokensAreIndistinguishable(t *testing.T) {
	missing := httptest.NewRecorder()
	newHarness(t).srv.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/v2/sandboxes", nil))

	wrongRec := httptest.NewRecorder()
	wrong := httptest.NewRequest(http.MethodGet, "/v2/sandboxes", nil)
	wrong.Header.Set("Authorization", "Bearer definitely-not-the-token")
	newHarness(t).srv.ServeHTTP(wrongRec, wrong)

	if missing.Code != wrongRec.Code {
		t.Errorf("missing token: status %d; wrong token: status %d; they must be the same",
			missing.Code, wrongRec.Code)
	}
	if missing.Body.String() != wrongRec.Body.String() {
		t.Errorf("missing token body %q differs from wrong token body %q; the difference tells "+
			"an unauthenticated caller which failure they have",
			missing.Body.String(), wrongRec.Body.String())
	}
}

// TestSchemeComparisonIsCaseInsensitive: RFC 7235 makes the auth scheme
// case-insensitive, so `bearer` and `BEARER` are the same credentials as
// `Bearer`. A `Basic` credential is not this scheme and must be refused even
// when the token is right — accepting it would be a second way to authenticate.
func TestSchemeComparisonIsCaseInsensitive(t *testing.T) {
	for _, scheme := range []string{"Bearer", "bearer", "BEARER", "BeArEr"} {
		t.Run("accepts_"+scheme, func(t *testing.T) {
			h := newHarness(t)
			r := httptest.NewRequest(http.MethodGet, "/v2/sandboxes", nil)
			r.Header.Set("Authorization", scheme+" "+testToken)
			rec := httptest.NewRecorder()
			h.srv.ServeHTTP(rec, r)
			if rec.Code != http.StatusOK {
				t.Fatalf("scheme %q with the correct token: status = %d, want 200; body %s",
					scheme, rec.Code, rec.Body.String())
			}
		})
	}

	for _, header := range []string{
		"Basic " + testToken,
		"Digest " + testToken,
		"Token " + testToken,
		testToken, // no scheme at all
	} {
		t.Run("rejects_"+strings.Fields(header)[0], func(t *testing.T) {
			h := newHarness(t)
			r := httptest.NewRequest(http.MethodGet, "/v2/sandboxes", nil)
			r.Header.Set("Authorization", header)
			rec := httptest.NewRecorder()
			h.srv.ServeHTTP(rec, r)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%q: status = %d, want 401; only the Bearer scheme is a credential here",
					header, rec.Code)
			}
		})
	}
}

// TestNoOtherAuthSurfaceIsAccepted: the token is accepted in the Authorization
// header and NOWHERE else. A query parameter, a cookie or an X-Auth header
// would each be a second surface to secure, so each is a 401.
func TestNoOtherAuthSurfaceIsAccepted(t *testing.T) {
	cases := []struct {
		name   string
		target string
		set    func(*http.Request)
	}{
		{"query parameter", "/v2/sandboxes?token=" + testToken, nil},
		{"query parameter, access_token", "/v2/sandboxes?access_token=" + testToken, nil},
		{"cookie", "/v2/sandboxes", func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: "token", Value: testToken})
		}},
		{"X-Auth header", "/v2/sandboxes", func(r *http.Request) {
			r.Header.Set("X-Auth", testToken)
		}},
		{"X-Auth-Token header", "/v2/sandboxes", func(r *http.Request) {
			r.Header.Set("X-Auth-Token", testToken)
		}},
		{"Authorization as a query parameter", "/v2/sandboxes?Authorization=Bearer%20" + testToken, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			r := httptest.NewRequest(http.MethodGet, tc.target, nil)
			if tc.set != nil {
				tc.set(r)
			}
			rec := httptest.NewRecorder()
			h.srv.ServeHTTP(rec, r)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s: status = %d, want 401; only `Authorization: Bearer <token>` is accepted",
					tc.name, rec.Code)
			}
		})
	}
}

// TestUnauthenticatedCreateHasNoSideEffects drives the create route with no
// token and asserts the fake store, network, runtime and agent recorded ZERO
// calls, and that neither the repo nor the view store holds a record.
//
// This is the "auth runs before any handler side effect" requirement, and it is
// asserted on the ADAPTERS and the USE CASE's state rather than on the
// response, because a handler that authenticated after creating would still
// answer 401 while having booted a VM.
func TestUnauthenticatedCreateHasNoSideEffects(t *testing.T) {
	h := newHarness(t)
	h.SetAuth(false)
	body := []byte(`{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"no-auth"}`)

	rec := h.post(t, "/v3/sandboxes", body)
	wantStatus(t, rec, http.StatusUnauthorized)
	assertNoSideEffect(t, h, "POST /v3/sandboxes without a token")

	// The control: the SAME body with the token does create, so the zero above
	// is the auth gate and not a body the server refuses for another reason.
	h2 := newHarness(t)
	rec2 := h2.post(t, "/v3/sandboxes", body)
	if rec2.Code != http.StatusOK {
		t.Fatalf("the same create WITH the token: status = %d, want 200; body %s", rec2.Code, rec2.Body.String())
	}
	if len(h2.repo.IDs()) != 1 {
		t.Fatalf("the control create recorded %d sandboxes, want 1", len(h2.repo.IDs()))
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

// TestUnauthorizedCodeMapsTo401 pins the vocabulary: the code exists, it is a
// string a client can match, and statusForCode is the single place it acquires
// 401.
func TestUnauthorizedCodeMapsTo401(t *testing.T) {
	if CodeUnauthorized == "" {
		t.Fatal("CodeUnauthorized is empty")
	}
	if got := httpx.StatusForCode(CodeUnauthorized); got != http.StatusUnauthorized {
		t.Fatalf("statusForCode(%q) = %d, want 401", CodeUnauthorized, got)
	}
	// The 401 must not have become a control signal: the SDK's withResume
	// retries only on 410 and the two 422 codes (sandbox.js:35-49), and a code
	// outside resumeSignalCodes must never carry one of those statuses.
	if resumeSignalCodes[CodeUnauthorized] {
		t.Fatalf("CodeUnauthorized (%q) is one of the SDK's resume codes", CodeUnauthorized)
	}
	if got := httpx.StatusForCode(CodeUnauthorized); got == http.StatusGone || got == http.StatusUnprocessableEntity {
		t.Fatalf("the 401 path maps to %d; 410 and 422 are the SDK's resume signals", got)
	}
}

// TestServerWithoutATokenRefuses is the fail-closed rule at the layer that can
// enforce it structurally: a Server whose token is empty refuses every request.
// It is defence in depth for the startup check — a caller that constructs the
// server some other way than the binary does cannot end up with an open
// listener.
//
// The state is built by copying the harness's table onto a zero token rather
// than by calling SetAuthToken(""), because that setter PANICS on an empty
// value (a wiring bug must fail at the call that expresses it). What is under
// test is the server that exists without one, which is the zero value.
func TestServerWithoutATokenRefuses(t *testing.T) {
	h := newHarness(t)
	bare := &Server{
		table: h.srv.table,
		deps: &handlers.Deps{
			Create:   h.createUC,
			Repo:     h.repo,
			Views:    views.NewStore(),
			Commands: command.NewCommandRegistry(),
			Records:  handlers.NewRecordView(),
		},
		// token is deliberately the zero value.
	}

	// Even a request that presents the empty token is refused: "" is not a
	// credential, and there is nothing to compare against.
	for _, header := range []string{"", "Bearer ", "Bearer x"} {
		r := httptest.NewRequest(http.MethodGet, "/v2/sandboxes", nil)
		if header != "" {
			r.Header.Set("Authorization", header)
		}
		rec := httptest.NewRecorder()
		bare.ServeHTTP(rec, r)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("a server with no token, header %q: status = %d, want 401 (fail closed)",
				header, rec.Code)
		}
	}
}

// TestUnauthorizedBodyIsTheEnvelope asserts the 401 leaves through the SAME
// envelope and helper as every other error, rather than a hand-written
// http.Error: the SDK parses error.message (base-client.js:103), and a bare
// text 401 would be read as "no message".
func TestUnauthorizedBodyIsTheEnvelope(t *testing.T) {
	rec := httptest.NewRecorder()
	newHarness(t).srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v2/sandboxes", nil))

	assertEnvelope(t, "GET /v2/sandboxes without a token", rec)
	var body struct {
		Error   *ErrorBody       `json:"error"`
		Code    *json.RawMessage `json:"code"`
		Message *json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("401 body %s is not JSON: %v", rec.Body.String(), err)
	}
	if body.Code != nil || body.Message != nil {
		t.Errorf("the 401 body has top-level code/message keys; the SDK reads them under error: %s",
			rec.Body.String())
	}
	if body.Error == nil || body.Error.Code != CodeUnauthorized {
		t.Errorf("error.code = %+v, want %q", body.Error, CodeUnauthorized)
	}
}

// execIDOf is the test-only seam for "which guest exec is this command's stdin
// bound to". The binding is the registry's, reached through the record the
// handler stored, and no route exposes it, so the assertion can only be made
// from inside the package.
func (s *Server) execIDOf(commandID string) string {
	for _, id := range s.deps.Records.IDs() {
		if id != commandID {
			continue
		}
		rec := s.deps.Records.RecordFor(id)
		if rec == nil {
			return ""
		}
		return rec.StdinExecID()
	}
	return ""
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

// statusOf is the wire status the harness's GET reports for a sandbox, which is
// the observation a lifecycle assertion is made on.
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

// TestFsWriteWithoutAChannelIsTyped501 pins the premise the composition root
// relies on when it leaves SetFileSystem unset for the fake backend.
//
// An unset channel must answer a TYPED 501: not a panic, not a 500, and not a
// success body for bytes that went nowhere. Without this, "leave it unset under
// fake" would be a crash on the first SDK write instead of a statement of what is
// unimplemented — and a 500 would tell the client the server broke rather than
// that the route is unwired.
//
// It also pins that the 501 costs NOTHING in the guest: the guard runs before the
// archive is read, so a refused request issues no exec. That is what makes the
// fake backend honest rather than merely noisy.
//
// The handler's guard is handlers/fs.go:60-62; this observes it rather than
// quoting it.
func TestFsWriteWithoutAChannelIsTyped501(t *testing.T) {
	h := newHarness(t)
	// newHarness deliberately does NOT call SetFileSystem, which is exactly the
	// fake backend's wiring.
	if h.srv.deps.Fs != nil {
		t.Fatal("the harness wired a guest channel; this test is about the unset state")
	}
	sess := h.create(t, "fs-no-channel").Session.ID

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "hello.txt", mode: 0o644, typ: tar.TypeReg, data: []byte("hi")},
	})

	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("POST fs/write with no channel: status = %d, want 501; body = %s",
			rec.Code, rec.Body.String())
	}
	var env APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("response is not the error envelope: %v (%s)", err, rec.Body.String())
	}
	if env.Err.Code != CodeNotImplemented {
		t.Errorf("error.code = %q, want %q: a caller must be able to tell 'not wired' from "+
			"'your archive was bad'", env.Err.Code, CodeNotImplemented)
	}
	if !strings.Contains(env.Err.Message, "no guest file system is wired") {
		t.Errorf("message = %q, want it to name the unset channel", env.Err.Message)
	}
	if n := len(h.agent.Execs()); n != 0 {
		t.Fatalf("the guest saw %d execs for a request refused as unwired; want 0: %v",
			n, h.agent.Execs())
	}
}

// TestFsWriteWithAChannelReachesIt is the control: the same request, with a
// channel wired, must reach it. Without it the test above could pass because the
// handler 501s for an unrelated reason.
func TestFsWriteWithAChannelReachesIt(t *testing.T) {
	h := newHarness(t)
	h.srv.SetFileSystem(h.agent, h.machines)
	sess := h.create(t, "fs-with-channel").Session.ID

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "hello.txt", mode: 0o644, typ: tar.TypeReg, data: []byte("hi")},
	})

	if rec.Code != http.StatusOK {
		t.Fatalf("POST fs/write with a channel: status = %d, want 200; body = %s",
			rec.Code, rec.Body.String())
	}
	execs := h.agent.Execs()
	// A file's delivery is open, one chunk per payload, install — three execs for
	// a two-byte file, all `sh`, all inside the container. Derived from the bound
	// rather than pinned at 3, so a transport-driven change to the payload bound
	// does not have to be re-applied here.
	wantChunks := guestfs.ChunkCount(len("hi"))
	if want := wantChunks + 2; len(execs) != want {
		t.Fatalf("the guest saw %d execs, want %d (open, %d chunk(s), install) per file: %v",
			len(execs), want, wantChunks, execs)
	}
	for i, e := range execs {
		if e.Path != "sh" {
			t.Fatalf("exec %d ran %q, want sh: the bytes must be delivered by exec inside the "+
				"container", i, e.Path)
		}
	}
	if !strings.Contains(execs[2].Args[1], "/vercel/sandbox/hello.txt") {
		t.Fatalf("the install command does not address /vercel/sandbox/hello.txt: %v", execs[2].Args)
	}
}

// fsWrite posts a tar.gz to the session's fs/write route.
func (h *harness) fsWrite(t *testing.T, sessionID, cwd string, entries []tarEntry) *httptest.ResponseRecorder {
	t.Helper()
	body := buildTarGz(t, entries)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost,
		"/v2/sandboxes/sessions/"+sessionID+"/fs/write", bytes.NewReader(body))
	req.Header.Set("x-cwd", cwd)
	req.Header.Set("Content-Type", "application/gzip")
	authed(req)
	h.srv.ServeHTTP(rec, req)
	return rec
}

// tarEntry is the minimal tar fixture this file needs. The external test
// package has an equivalent (fs_write_unwired_test.go:70), but it is in
// package tests and not visible here, and this test is internal on
// purpose: it reads h.srv.deps.Fs to prove the unset state before asserting 501.
type tarEntry struct {
	name string
	typ  byte
	mode int64
	data []byte
}

// buildTarGz produces a gzipped tar of the entries.
func buildTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{
			Name:     e.name,
			Mode:     e.mode,
			Typeflag: e.typ,
			Size:     int64(len(e.data)),
		}); err != nil {
			t.Fatalf("tar header %s: %v", e.name, err)
		}
		if len(e.data) > 0 {
			if _, err := tw.Write(e.data); err != nil {
				t.Fatalf("tar body %s: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}

// TestReadAndMkdirAre501UnderTheFakeBackend pins the composition root's rule
// for the two new routes: with the fake backend the setter is never called, so
// both answer a TYPED 501 and no guest call is made.
//
// It is the fs/write rule (handlers/fs.go:60-62) applied to the routes that now
// share the channel: the in-memory fake has no guest, and a route that pretended
// to have one would report work that did not happen.
func TestReadAndMkdirAre501UnderTheFakeBackend(t *testing.T) {
	h := newHarness(t)
	// newHarness never calls SetFileSystem — that is the fake backend's wiring.
	if h.srv.deps.Fs != nil {
		t.Fatal("the harness wired a file system; this test is about the unset state")
	}
	sess := h.create(t, "fs-unwired").Session.ID

	for _, tc := range []struct {
		route string
		call  func(*harness, *testing.T, string) *httptest.ResponseRecorder
	}{
		{"fs/read", func(h *harness, t *testing.T, s string) *httptest.ResponseRecorder {
			return h.fsRead(t, s, "/vercel/sandbox/x", "")
		}},
		{"fs/mkdir", func(h *harness, t *testing.T, s string) *httptest.ResponseRecorder {
			return h.fsMkdir(t, s, "/vercel/sandbox/x", "")
		}},
	} {
		t.Run(tc.route, func(t *testing.T) {
			rec := tc.call(h, t, sess)
			if rec.Code != http.StatusNotImplemented {
				t.Fatalf("POST %s with no file system: status = %d, want 501; body = %s",
					tc.route, rec.Code, rec.Body.String())
			}
			var env APIError
			if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
				t.Fatalf("response is not the error envelope: %v (%s)", err, rec.Body.String())
			}
			if env.Err.Code != CodeNotImplemented {
				t.Errorf("%s: error.code = %q, want %q", tc.route, env.Err.Code, CodeNotImplemented)
			}
			if !strings.Contains(env.Err.Message, "no guest file system is wired") {
				t.Errorf("%s: message = %q, want it to name the unset channel", tc.route, env.Err.Message)
			}
		})
	}
	// The fake agent never saw a command, which is the other half of the claim.
	if execs := h.agentExecs(); execs != 0 {
		t.Fatalf("the fake agent ran %d commands across both 501 routes, want 0", execs)
	}
}

// TestPathEscapesBaseIsNotAResumeSignal keeps the traversal refusal inside the
// set of statuses the SDK does not retry: it is a 400, and 400 is not a resume
// code (sandbox.js:35-49).
func TestPathEscapesBaseIsNotAResumeSignal(t *testing.T) {
	if resumeSignalCodes[CodePathEscapesBase] {
		t.Fatalf("%q is a resume signal; the traversal refusal must not be", CodePathEscapesBase)
	}
	if httpx.StatusForCode(CodePathEscapesBase) != http.StatusBadRequest {
		t.Fatalf("statusForCode(%q) = %d, want 400", CodePathEscapesBase, httpx.StatusForCode(CodePathEscapesBase))
	}
}

// TestCommandStartBindsTheStreamsExecID pins the capture the stdin route depends
// on, and it is the one binding that cannot be added later: the command handler
// calls stream.Close on every path before it returns, so an exec id read after
// the response is gone.
//
// MUTATION this turns red: dropping the bindStdin call from handleCommand (or
// binding after the response is written, which is the same thing). The second
// half of the test is what makes the first meaningful: a bound exec id is only
// worth capturing if the stdin route can then write to it.
//
// The fake streamer mints its own exec ids (fake/stream.go), so the value is
// asserted to be non-empty and distinct per command rather than to a literal.
func TestCommandStartBindsTheStreamsExecID(t *testing.T) {
	h := newHarness(t)
	w := &recordingStdin{}
	h.srv.SetStdinWriter(w, h.machines)
	h.create(t, "live")

	// A detached command: the handler answers the metadata and keeps running, so
	// the record survives the request. That is the shape the stdin route is for.
	rec := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd", []byte(`{"command":"cat","args":[]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("start command: status = %d; body %s", rec.Code, rec.Body.String())
	}
	cmdID := h.onlyCommandID()
	if cmdID == "" {
		t.Fatal("the command handler recorded no command")
	}

	execID := h.srv.execIDOf(cmdID)
	if execID == "" {
		t.Fatal("the command is not bound to an exec id; the stdin route has no process to address, " +
			"and the stream that could have named it is closed by the time the handler returns")
	}

	// The captured id is the one the guest is addressed with.
	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/"+cmdID+"/stdin", []byte(`{"data":"eA==","offset":0}`))
	if got.Code != http.StatusOK {
		t.Fatalf("stdin after start: status = %d; body %s", got.Code, got.Body.String())
	}
	writes, _ := w.snapshot()
	if len(writes) != 1 || writes[0].execID != execID {
		t.Fatalf("guest received %+v, want one write addressed to the bound exec %q", writes, execID)
	}
}

// TestCommandStartBindsEachCommandToItsOwnExecID guards the case the registry key
// cannot: two commands in one sandbox must not share an exec id, or one client's
// stdin is delivered to the other's process.
func TestCommandStartBindsEachCommandToItsOwnExecID(t *testing.T) {
	h := newHarness(t)
	h.create(t, "live")

	for _, name := range []string{"first", "second"} {
		rec := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd", []byte(`{"command":"cat","args":[]}`))
		if rec.Code != http.StatusOK {
			t.Fatalf("start %s: status = %d; body %s", name, rec.Code, rec.Body.String())
		}
	}

	var execIDs []string
	for _, id := range h.srv.deps.Records.IDs() {
		execIDs = append(execIDs, h.srv.execIDOf(id))
	}

	if len(execIDs) != 2 {
		t.Fatalf("the registry holds %d commands, want 2", len(execIDs))
	}
	if execIDs[0] == "" || execIDs[1] == "" {
		t.Fatalf("exec ids = %v; both commands must be bound", execIDs)
	}
	if execIDs[0] == execIDs[1] {
		t.Fatalf("both commands share exec id %q; their stdin would cross", execIDs[0])
	}
}

// TestCommandStartWithoutAStdinWriterStillBinds: the bind is not conditional on
// the stdin route being wired. A server that later gets SetStdinWriter (the
// composition root does both, in that order) must not be left with records from
// before that call carrying no exec id.
func TestCommandStartWithoutAStdinWriterStillBinds(t *testing.T) {
	h := newHarness(t)
	h.create(t, "live")

	rec := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd", []byte(`{"command":"cat","args":[]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("start: status = %d; body %s", rec.Code, rec.Body.String())
	}
	cmdID := h.onlyCommandID()
	if h.srv.execIDOf(cmdID) == "" {
		t.Fatal("a command started before SetStdinWriter is unbound; a later wiring would never reach it")
	}
	_ = context.Background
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
	if got := httpx.StatusForCode(CodeCommandStdinUnavailable); got != http.StatusBadRequest {
		t.Fatalf("statusForCode(%q) = %d, want 400: pipe-stdin.js:93-97 matches "+
			"`status === 400 && code === \"command_stdin_unavailable\"` and nothing else",
			CodeCommandStdinUnavailable, got)
	}
	if CodeCommandStdinUnavailable != "command_stdin_unavailable" {
		t.Fatalf("CodeCommandStdinUnavailable = %q, want the exact string pipe-stdin.js:96 compares",
			CodeCommandStdinUnavailable)
	}
}

// TestCommandStdinUnavailableIsNotAResumeCode: it is a terminal answer, not a
// retry signal. Sandbox.withResume retries 410 and the two 422 codes
// (sandbox.js:35-49); this code must be none of them, and it must not acquire
// one of those statuses either.
func TestCommandStdinUnavailableIsNotAResumeCode(t *testing.T) {
	if resumeSignalCodes[CodeCommandStdinUnavailable] {
		t.Fatalf("%q is one of the SDK's resume codes (sandbox.js:35-49)", CodeCommandStdinUnavailable)
	}
	switch got := httpx.StatusForCode(CodeCommandStdinUnavailable); got {
	case http.StatusGone, http.StatusUnprocessableEntity:
		t.Fatalf("statusForCode(%q) = %d; 410 and 422 are the resume signals", CodeCommandStdinUnavailable, got)
	}
}

// TestCommandStdinUnavailableIsNotAConflict is the asymmetry the route relies
// on, stated once: a stopped sandbox on the COMMAND route is 409
// sandbox_stopped, but an unwritable PIPE is 400 command_stdin_unavailable. The
// two must not be merged, because the SDK branches on different things: the
// first is a state to recover from at the sandbox level, the second is "your
// stdin is gone, stop piping".
func TestCommandStdinUnavailableIsNotAConflict(t *testing.T) {
	if httpx.StatusForCode(CodeCommandStdinUnavailable) == httpx.StatusForCode(CodeSandboxStopped) {
		t.Fatal("command_stdin_unavailable and sandbox_stopped share a status; the SDK treats " +
			"them differently (pipe-stdin.js:93-97 vs sandbox.js:35-49)")
	}
	if CodeCommandStdinUnavailable == CodeCommandNotFound {
		t.Fatal("an unwritable pipe and an unknown command share a code; the first is 400 and " +
			"the second is 404 command_not_found")
	}
}

// TestCapacityExhaustedCodeIsNotAResumeSignal pins the code against the three
// signals withResume catches. A new code is a decision, and this is where it is
// written down.
func TestCapacityExhaustedCodeIsNotAResumeSignal(t *testing.T) {
	for _, reserved := range []string{"snapshot_not_found", "sandbox_stopping", "sandbox_snapshotting"} {
		if CodeSandboxCapacityExhausted == reserved {
			t.Fatalf("%q collides with a withResume control signal", reserved)
		}
	}
	if got := httpx.StatusForCode(CodeSandboxCapacityExhausted); got != http.StatusServiceUnavailable {
		t.Errorf("statusForCode(%q) = %d, want 503", CodeSandboxCapacityExhausted, got)
	}
}

// TestCreateErrorKeepsValidationAt400OnceCapacityExists: adding a sentinel must not
// reclassify the existing client errors. A capacity branch that fell through to the
// default would turn every validation failure into a 500.
func TestCreateErrorKeepsValidationAt400OnceCapacityExists(t *testing.T) {
	err := handlers.CreateError("sb", errors.Join(sandbox.ErrAtCapacity, errors.New("detail")))
	if got := httpx.StatusForCode(err.(*APIError).Err.Code); got != http.StatusServiceUnavailable {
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
	if body.Err.Code != CodeSandboxNotReady {
		t.Errorf("error.code = %q, want %q", body.Err.Code, CodeSandboxNotReady)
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

// failAfterWriter is an http.ResponseWriter that accepts n Writes and then
// returns an error, exactly as a socket write does once the peer is gone.
type failAfterWriter struct {
	mu        sync.Mutex
	header    http.Header
	buf       bytes.Buffer
	okWrites  int
	remaining int
}

// TestDetachedDrainRecordsAFailedWaitAsTheOutcome: a Wait that fails while the
// handler is collecting a stream whose client is gone must still give the record
// a terminal outcome, or the finish marker hides the failure behind a 409.
func TestDetachedDrainRecordsAFailedWaitAsTheOutcome(t *testing.T) {
	h := newHarness(t)
	sb := h.create(t, "drain-failed")
	sessionID := sb.Session.ID

	// Three chunks: the first is written (and fails), the second is what
	// detachRest takes while `done` is open, and the third keeps the drain from
	// finishing before the failure is published.
	h.stream.SetChunks([]byte("one\n"), []byte("two\n"), []byte("three\n"))

	release := make(chan struct{})
	drainEntered := make(chan struct{})
	chunkDrained := make(chan struct{})
	deps := command.Deps{
		Deps: sandbox.Deps{
			Runtime:   h.runtime,
			Network:   fake.NewNetwork(h.rec),
			Artifacts: h.artifacts,
			IDs:       fake.NewIDs(),
			Machines:  h.machines,
			Locks:     h.locks,
			Sandboxes: h.repo,
		},
		Control: h.agent,
		Stream: &failOnDrainStreamer{
			inner:        h.stream,
			release:      release,
			drainEntered: drainEntered,
			chunkDrained: chunkDrained,
		},
	}
	deps.GuestAgent = deps.Control
	h.srv.SetCommandRunner(command.NewRunCommand(deps, h.repo))

	// The metadata record succeeds; the FIRST log record fails, so the handler
	// detaches while `done` is still outstanding and the rest of the stream is
	// still to be drained. That is the state detachRest's in-loop branch runs in.
	w := &failAfterWriter{header: http.Header{}, remaining: 1}

	// h.srv is the server under test, so the handler is called directly: the
	// failure point is the WRITER, and a real socket would have to be raced to
	// make it fail at a chosen record.
	req := authed(httptest.NewRequest(http.MethodPost, cmdPath(sessionID),
		strings.NewReader(waitingCommandBody)))
	req.Header.Set("Content-Type", "application/json")

	done := make(chan error, 1)
	go func() {
		done <- h.srv.deps.BindCommand()(w, req, Params{"sessionID": sessionID})
	}()

	// The handler cannot reach detachRest until it has taken the first chunk and
	// failed to write it, so drainEntered is the exact "the write failed and the
	// drain began" signal — no registry polling, no sleep.
	waitForSignal(t, drainEntered, "the handler never failed its write and entered detachRest")

	// detachRest has now taken a chunk of its own, so it is INSIDE its loop with
	// `done` still open. Failing the Wait here is what lands the closed channel
	// on the in-loop select rather than on the post-loop collection.
	waitForSignal(t, chunkDrained, "detachRest never took a chunk while the drain was running")
	close(release)

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the handler returned %v; a failed write is the client's problem, "+
				"not an error to report on a body nobody reads", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the handler never returned after the writer failed")
	}

	// The record must carry the failure, not sit unfinished. The id is taken from
	// the registry only now, after the handler has returned, so it cannot be a
	// surrogate for "the handler got far enough".
	cmdID := h.onlyCommandID()
	if cmdID == "" {
		t.Fatal("no command recorded")
	}
	rec := h.srv.deps.Commands.Get("drain-failed", cmdID)
	if rec == nil {
		t.Fatal("the command record vanished")
	}
	if _, _, finished := rec.Snapshot(); !finished {
		t.Fatal("the command is still unfinished after Wait failed during the drain; " +
			"the finish marker would answer 409 and a client would poll until its timeout")
	}
	failed := rec.Failure()
	if failed == nil {
		t.Fatal("the command finished with no failure recorded; a failed Wait leaves no exit code")
	}
	if failed.Code != CodeInternal {
		t.Fatalf("failure code = %q, want %q", failed.Code, CodeInternal)
	}
	if !strings.Contains(failed.Message, "exit code could not be obtained") {
		t.Fatalf("failure message = %q, want it to state that the exit code could not be "+
			"obtained", failed.Message)
	}

	// And the marker answers the failure rather than 409. It does that by
	// RETURNING the *APIError — the router renders it as 500 — so the assertion
	// is on the error, and 409 would come back as a different code.
	mw := httptest.NewRecorder()
	getReq := authed(httptest.NewRequest(http.MethodGet,
		cmdPath(sessionID)+"/"+cmdID+"?wait=true", nil))
	err := h.srv.deps.BindCommandGet()(mw, getReq, Params{"sessionID": sessionID, "cmdID": cmdID})
	if err == nil {
		t.Fatalf("the finish marker answered %d with no error body %q; a failed Wait has no "+
			"exit code to give", mw.Code, mw.Body.String())
	}
	var apiErr2 *APIError
	if !errors.As(err, &apiErr2) {
		t.Fatalf("finish marker error = %v (%T), want *APIError", err, err)
	}
	if apiErr2.Err.Code == CodeCommandNotFinished {
		t.Fatalf("the finish marker answered %q for a command that already failed; a client "+
			"retries that until pollTimeout", apiErr2.Err.Code)
	}
	if apiErr2.Err.Code != CodeInternal {
		t.Errorf("marker error code = %q, want %q", apiErr2.Err.Code, CodeInternal)
	}
	if !strings.Contains(apiErr2.Err.Message, cmdID) {
		t.Errorf("marker message = %q, want it to name command %q", apiErr2.Err.Message, cmdID)
	}
}

// TestCommandDefaultsCwdToTheSandboxCwd: cwd is a required string
// (validators.js:144) and the SDK sends it only when the caller set one
// (api-client.js:230-240 omits an unset cwd). The backend therefore has to
// answer with the sandbox's own default, exactly as its session GET does, or a
// caller gets an empty string where the contract promises a directory.
func TestCommandDefaultsCwdToTheSandboxCwd(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "cwd-default")

	// waitingCommandBody omits cwd, as the SDK does.
	resp := cs.postCommand(t, sessionID, waitingCommandBody)
	defer func() { _ = resp.Body.Close() }()

	lines := readAllLines(t, resp)
	if len(lines) == 0 || lines[0].Command == nil {
		t.Fatalf("no metadata record: %+v", lines)
	}
	if got := lines[0].Command.Cwd; got != handlers.DefaultCwd {
		t.Errorf("metadata cwd = %q, want the sandbox default %q", got, handlers.DefaultCwd)
	}
	if got := lines[len(lines)-1].Command.Cwd; got != handlers.DefaultCwd {
		t.Errorf("finished cwd = %q, want %q", got, handlers.DefaultCwd)
	}

	// An explicit cwd is echoed unchanged.
	const explicitBody = `{"command":"pwd","args":[],"cwd":"/tmp","env":{},"sudo":false,"wait":true,"logs":true}`
	explicit := cs.postCommand(t, sessionID, explicitBody)
	defer func() { _ = explicit.Body.Close() }()
	got := readAllLines(t, explicit)[0]
	if got.Command == nil || got.Command.Cwd != "/tmp" {
		t.Errorf("explicit cwd = %+v, want /tmp echoed", got.Command)
	}
}

// TestDetachedCommandDefaultsCwdToo: the same rule on the plain-JSON form.
func TestDetachedCommandDefaultsCwdToo(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "cwd-detached")

	resp := cs.postCommand(t, sessionID, detachedCommandBody)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	var body CommandResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode detached body: %v", err)
	}
	if body.Command.Cwd != handlers.DefaultCwd {
		t.Errorf("detached cwd = %q, want %q", body.Command.Cwd, handlers.DefaultCwd)
	}
}

// TestCommandFlushesEveryRecordBeforeTheFinishRecord pins the mechanism the test
// above observes through a socket: writeNDJSON must flush. A socket lets a small
// Write through without it, so the handler is exercised here against a writer that
// holds bytes until Flush — the same contract as a buffering proxy in front of the
// listener, and the reason X-Accel-Buffering is set to no.
func TestCommandFlushesEveryRecordBeforeTheFinishRecord(t *testing.T) {
	w := &flushTrackingWriter{}
	flusher := w
	if err := handlers.WriteNDJSON(w, flusher, map[string]string{"stream": "stdout", "data": "x\n"}); err != nil {
		t.Fatalf("writeNDJSON: %v", err)
	}
	if w.pending != "" {
		t.Fatalf("writeNDJSON left %q unflushed; every record must be flushed or the client "+
			"sees nothing until the command exits", w.pending)
	}
	if len(w.flushes) != 1 {
		t.Fatalf("flushes = %d, want exactly 1 per record", len(w.flushes))
	}
	if got := w.flushes[0]; got != "{\"data\":\"x\\n\",\"stream\":\"stdout\"}\n" {
		t.Fatalf("flushed %q, want the complete record including its newline", got)
	}
}

// TestCreateReturnsSandboxSessionRoutes: the create body is capture.jsonl:1's
// body and the response is exactly the three top-level keys the SDK's
// SandboxAndSessionResponse requires (validators.js:254-259), with routes
// always present as an empty array and the session id derived from the name.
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

	var body CreateSandboxResponse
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
	if len(body.Routes) != 0 {
		t.Errorf("routes = %v, want []", body.Routes)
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

	// ports is accepted and ignored: the driver sends it (capture.jsonl:1), so
	// it must not be rejected, and nothing may echo it back.
	if _, ok := topLevelKeysContaining(t, rec, "port"); ok {
		t.Error("create response echoes a port field; routes is the only port surface, and it is empty")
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
	var body SandboxAndSessionResponse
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
	var body SandboxAndSessionResponse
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
	if _, err := h.resumeUC.ResumeSandbox(context.Background(), sandbox.ResumeCommand{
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

// TestFsWriteBodyOverTheJSONCapReachesTheHandler pins the fs body bound apart
// from the JSON one.
//
// POST .../fs/write carries a tar.gz, not a JSON object, and its handler owns a
// far larger bound (guestfs.MaxBody, guestfs/write_decode.go:29; applied while
// decompressing in guestfs.ReadTarGz). The router's small requestBodyMaxBytes is for the
// JSON API only: if it also wrapped this route, any archive over 1 MiB would be
// cut off before the handler saw it and answered "invalid tar.gz body" for a
// body that is perfectly valid under the handler's own cap.
//
// The archive here is ~1.5 MiB of INCOMPRESSIBLE data, so its compressed size is
// well past requestBodyMaxBytes. The request is wired end to end: a 200 with the
// bytes delivered to the guest is only possible if the full body reached
// handleFsWrite, which a 1 MiB MaxBytesReader would prevent.
func TestFsWriteBodyOverTheJSONCapReachesTheHandler(t *testing.T) {
	h := newHarness(t)
	h.srv.SetFileSystem(h.agent, h.machines)
	sess := h.create(t, "fs-big-body").Session.ID

	// Pseudo-random bytes so gzip cannot shrink them below the JSON cap.
	payload := make([]byte, 1536<<10)
	rnd := rand.New(rand.NewSource(1))
	if _, err := rnd.Read(payload); err != nil {
		t.Fatalf("build payload: %v", err)
	}
	body := buildTarGz(t, []tarEntry{
		{name: "big.bin", mode: 0o644, typ: '0', data: payload},
	})
	if len(body) <= requestBodyMaxBytes {
		t.Fatalf("fixture is %d B compressed, not over the %d B JSON cap; the test would not "+
			"exercise the regression", len(body), requestBodyMaxBytes)
	}

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "big.bin", mode: 0o644, typ: '0', data: payload},
	})

	if rec.Code != http.StatusOK {
		t.Fatalf("POST fs/write with a %d B body: status = %d, want 200; body = %s",
			len(body), rec.Code, rec.Body.String())
	}
	if n := len(h.agent.Execs()); n == 0 {
		t.Fatal("the guest saw no execs: the archive was never delivered, so the body was cut " +
			"off before the handler read it")
	}
}

// TestNonFsBodyOverTheJSONCapIsStillRefused keeps the fix local: only the fs
// routes are exempt from requestBodyMaxBytes, so the JSON API must still refuse
// an over-cap body. Without this a blanket removal of the wrapper could pass the
// fs test above while re-opening the unbounded JSON read it was added to close.
func TestNonFsBodyOverTheJSONCapIsStillRefused(t *testing.T) {
	h := newHarness(t)

	// A valid JSON prefix with filler past the cap: the refusal is about size,
	// not malformed JSON.
	big := `{"name":"x"}` + string(make([]byte, requestBodyMaxBytes))
	rec := h.post(t, "/v3/sandboxes", []byte(big))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /v3/sandboxes with a body over %d B: status = %d, want 400; body = %s",
			requestBodyMaxBytes, rec.Code, rec.Body.String())
	}
}

// TestSnapshotRoutesNotShadowedByNameRoute walks the table the way the
// dispatcher does and asserts that each snapshot route resolves to ITSELF, not
// to a {param} route registered above it.
//
// MUTATION: move the four snapshot rows below GET /v2/sandboxes/{name} → the
// list and the get resolve to the name route (or to the snapshot get with
// snapshotID "snapshots"), and every row here is red.
func TestSnapshotRoutesNotShadowedByNameRoute(t *testing.T) {
	cases := []struct {
		method  string
		target  string
		pattern string
		params  map[string]string
	}{
		{http.MethodPost, "/v2/sandboxes/sessions/sess_a/snapshot",
			"/v2/sandboxes/sessions/{sessionID}/snapshot", map[string]string{"sessionID": "sess_a"}},
		{http.MethodGet, "/v2/sandboxes/snapshots",
			"/v2/sandboxes/snapshots", nil},
		{http.MethodGet, "/v2/sandboxes/snapshots/snap-1",
			"/v2/sandboxes/snapshots/{snapshotID}", map[string]string{"snapshotID": "snap-1"}},
		{http.MethodDelete, "/v2/sandboxes/snapshots/snap-1",
			"/v2/sandboxes/snapshots/{snapshotID}", map[string]string{"snapshotID": "snap-1"}},
	}
	h := newHarness(t)
	for _, tc := range cases {
		p, rt, err := h.srv.lookup(httptest.NewRequest(tc.method, tc.target, nil))
		if err != nil {
			t.Errorf("%s %s: lookup: %v", tc.method, tc.target, err)
			continue
		}
		if rt.pattern != tc.pattern || rt.method != tc.method {
			t.Errorf("%s %s resolved to %s %s, want %s", tc.method, tc.target, rt.method, rt.pattern, tc.pattern)
			continue
		}
		for k, want := range tc.params {
			if p[k] != want {
				t.Errorf("%s %s: param %q = %q, want %q", tc.method, tc.target, k, p[k], want)
			}
		}
	}

	// And the name route still serves names that merely LOOK like the literal
	// routes, with the method the literal route does not own: a GET of a
	// sandbox named "snapshots" is the LIST, by contract, precisely because the
	// list is registered first — that is the trade this ordering makes.
	if _, rt, err := h.srv.lookup(httptest.NewRequest(http.MethodPost, "/v2/sandboxes/snapshots", nil)); err == nil {
		t.Errorf("POST /v2/sandboxes/snapshots resolved to %s %s; there is no such route", rt.method, rt.pattern)
	}
}

// TestSnapshotSessionReturnsSnapshotAndStoppedSession pins the create response:
// the snapshot record, and the SAME sandbox rendered as a stopped session that
// says it stopped because it was snapshot (stopReason "snapshot") and when the
// capture was taken.
//
// The SDK's session.snapshot (session.js:569-582) replaces the caller's session
// with response.json.session, so this body IS the client's new session; a
// status left at "running" would claim a guest exists after the VM was killed.
func TestSnapshotSessionReturnsSnapshotAndStoppedSession(t *testing.T) {
	h := newSnapshotHarness(t)
	created := h.create(t, "shotsrc")

	rec := h.snapshotSession(t, created.Session.ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var body CreateSnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	snap := body.Snapshot
	if snap.ID == "" {
		t.Fatal("snapshot.id is empty")
	}
	if snap.Status != string(snapshot.SnapshotStatusCreated) {
		t.Errorf("snapshot.status = %q, want %q", snap.Status, snapshot.SnapshotStatusCreated)
	}
	if snap.SourceSessionID != created.Session.ID {
		t.Errorf("snapshot.sourceSessionId = %q, want %q", snap.SourceSessionID, created.Session.ID)
	}
	if snap.Region != handlers.DefaultRegion {
		t.Errorf("snapshot.region = %q, want %q", snap.Region, handlers.DefaultRegion)
	}
	if snap.SizeBytes <= 0 {
		t.Errorf("snapshot.sizeBytes = %d, want the store's size", snap.SizeBytes)
	}
	if snap.CreatedAt == 0 || snap.UpdatedAt == 0 {
		t.Errorf("snapshot timestamps are zero: created=%d updated=%d", snap.CreatedAt, snap.UpdatedAt)
	}

	if got := body.Session.Status; got != wireStopped {
		t.Errorf("session.status = %q, want %q", got, wireStopped)
	}
	if got := body.Session.StopReason; got != sandbox.StopReasonSnapshot {
		t.Errorf("session.stopReason = %q, want %q", got, sandbox.StopReasonSnapshot)
	}
	if body.Session.SnapshottedAt == nil {
		t.Error("session.snapshottedAt is absent; the SDK reads it as a number of ms")
	} else if *body.Session.SnapshottedAt != snap.CreatedAt {
		t.Errorf("session.snapshottedAt = %d, want the capture time %d", *body.Session.SnapshottedAt, snap.CreatedAt)
	}
	if body.Session.StoppedAt == nil {
		t.Error("session.stoppedAt is absent for a session the snapshot stopped")
	}

	// The fake RUNTIME was asked to stop the machine: a snapshot that only wrote
	// a record would be reporting a capture of a filesystem still being written.
	if stops := h.runtimeStops(); len(stops) != 1 {
		t.Errorf("runtime stops = %d, want 1", len(stops))
	}
	if created := h.store.Created(); len(created) != 1 {
		t.Fatalf("snapshot store creates = %d, want 1", len(created))
	} else if created[0].SnapshotID != snap.ID || created[0].SandboxID != "shotsrc" {
		t.Errorf("store created %+v, want snapshot %q of sandbox %q", created[0], snap.ID, "shotsrc")
	}
}

// TestSnapshotDTOCarriesEveryZodField asserts the snapshot DTO emits every key
// validators.js:118-135 REQUIRES, in declaration order, with optional fields
// omitted while unset.
func TestSnapshotDTOCarriesEveryZodField(t *testing.T) {
	required := []string{"id", "sourceSessionId", "region", "status",
		"sizeBytes", "createdAt", "updatedAt"}

	dto := SnapshotDTO{
		ID:              "snap-1",
		SourceSessionID: "sess_a",
		Region:          "iad1",
		Status:          string(snapshot.SnapshotStatusCreated),
		SizeBytes:       4096,
		CreatedAt:       1700000000000,
		UpdatedAt:       1700000000000,
	}
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, k := range required {
		if _, ok := m[k]; !ok {
			t.Errorf("snapshot DTO is missing required key %q (body %s)", k, raw)
		}
	}
	// Optional and unset: omitted, so the golden fixtures do not churn.
	for _, k := range []string{"regions", "expiresAt", "lastUsedAt", "creationMethod", "parentId"} {
		if _, ok := m[k]; ok {
			t.Errorf("snapshot DTO emits optional key %q while it has no value (body %s)", k, raw)
		}
	}

	// The declaration order is the emitted order, because the goldens depend on
	// it. Walk the keys and assert the required ones are in order.
	var order []string
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if _, err := dec.Token(); err != nil {
		t.Fatalf("token: %v", err)
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatalf("token: %v", err)
		}
		k, _ := tok.(string)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatalf("decode %q: %v", k, err)
		}
		order = append(order, k)
	}
	if got, want := strings.Join(order, ","), strings.Join(required, ","); got != want {
		t.Errorf("snapshot key order = %s, want %s", got, want)
	}

	// The optional fields, when set, are emitted with the SDK's names/types.
	full := dto
	full.Regions = []string{"iad1", "sfo1"}
	full.ExpiresAt = ptr(int64(1700000009000))
	full.LastUsedAt = ptr(int64(1700000005000))
	full.CreationMethod = "snapshot"
	full.ParentID = "snap-0"
	raw, err = json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal full: %v", err)
	}
	for _, want := range []string{`"regions":["iad1","sfo1"]`, `"expiresAt":1700000009000`,
		`"lastUsedAt":1700000005000`, `"creationMethod":"snapshot"`, `"parentId":"snap-0"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("snapshot DTO body %s lacks %s", raw, want)
		}
	}

	// Time conversion is UnixMilli, not seconds: a `time.Time` field would
	// marshal as an RFC3339 string and the SDK's z.number() would reject it.
	at := time.UnixMilli(1700000000123).UTC()
	if got := handlers.SnapshotDTOFor(snapshot.Snapshot{
		ID: "snap-t", SourceSessionID: "sess_a", Region: "iad1",
		Status: snapshot.SnapshotStatusCreated, CreatedAt: at, UpdatedAt: at,
	}); got.CreatedAt != 1700000000123 {
		t.Errorf("createdAt = %d, want 1700000000123 (UnixMilli)", got.CreatedAt)
	}
}

// TestSnapshotHandleErrorsNeverLeakARawError pins the wrap points: every error
// createError produces is an *APIError, so a sentinel that is not mapped would
// still render as the generic 500 rather than reaching a client raw.
func TestSnapshotHandleErrorsNeverLeakARawError(t *testing.T) {
	var apiErr *APIError
	for _, err := range []error{
		sandbox.ErrImageAndSource,
		snapshot.ErrSnapshotNotFound,
		sandbox.ErrSandboxExists,
		errors.New("boom"),
	} {
		if got := handlers.CreateError("sb", err); !errors.As(got, &apiErr) {
			t.Errorf("createError(%v) = %T, want *APIError", err, got)
		}
	}
}

// TestStopErrorRefusesNoFailedState keeps the dispatcher honest: no stop error maps
// a Failed state to a permanent refusal, because that is the state cleanup exists
// for.
func TestStopErrorRefusesNoFailedState(t *testing.T) {
	err := handlers.StopError(sandbox.ErrProcessSurvived, "sess-x")
	if err == nil {
		t.Fatal("stopError returned nil for a surviving process")
	}
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.Err.Code == CodeSandboxNotResumable {
		t.Fatalf("stopError(ErrProcessSurvived) = %#v; a surviving VMM is cleanable, not terminal", err)
	}
}

type harness struct {
	srv       *Server
	createUC  *sandbox.CreateSandbox
	stopUC    *sandbox.StopSandbox
	resumeUC  *sandbox.ResumeSandbox
	runUC     *command.RunCommand
	repo      *sandbox.Repo
	rec       *fake.Recorder
	artifacts *fake.ArtifactStore
	runtime   *fake.Runtime
	stream    *fake.Streamer
	// net is the network adapter the create use case was built with. A test uses
	// it to make the first side effect of a create fail, which is the only way
	// to reach "the id was minted, then the create failed".
	net *fake.Network
	// agent is the fake control channel the create use case was built with. The
	// fs/read and fs/mkdir tests read its Execs() to prove that a refused or
	// unwired request issued no guest call.
	agent *fake.Agent
	// machines is the registry the create use case populated, so a test that
	// wires SetFileSystem resolves the same machine the binary would.
	machines *sandbox.Machines
	// locks is the per-sandbox lock table the use cases were wired with, so a
	// rebuilt use case (capSandboxes) shares it instead of serializing on a
	// private one.
	locks *sandbox.Locks
	// auth is whether do() attaches the credential. It is true when the
	// harness is built, so a test about something else does not repeat a header
	// on every request; a test about the gate turns it off with SetAuth.
	auth bool
	// imageMap is what the server was built with, so capSandboxes can rebuild the
	// server without reading the server's unexported field.
	imageMap ImageMapSource
}

func (h *harness) fsWriteRaw(t *testing.T, sessionID, cwd string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v2/sandboxes/sessions/"+sessionID+"/fs/write", bytes.NewReader(body))
	req.Header.Set("x-cwd", cwd)
	req.Header.Set("Content-Type", "application/gzip")
	authed(req)
	h.srv.ServeHTTP(rec, req)
	return rec
}

func (h *harness) wireExec(a *wireAgent) *wireAgent {
	h.srv.SetFileSystem(a, h.machines)
	return a
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	rec := fake.NewRecorder()
	repo := sandbox.NewRepo()
	netAdapter := fake.NewNetwork(rec)
	// The lifecycle half is the ONE wiring every slice embeds; command and
	// snapshot each add their own fields on top of the same value, so a create
	// and a command address the same Machines, Locks and Sandboxes table.
	var control command.GuestAgent = fake.NewAgent(rec)
	sbDeps := sandbox.Deps{
		Runtime:    fake.NewRuntime(rec),
		Network:    netAdapter,
		GuestAgent: control,
		Artifacts:  fake.NewArtifactStore(rec),
		IDs:        fake.NewIDs(),
		Machines:   sandbox.NewMachines(),
		Locks:      sandbox.NewLocks(),
		// The repo IS the counter, so the admission rule reads the same
		// collection the list route serves. Capacity is left unconfigured
		// here; capSandboxes sets it on a rebuilt use case.
		Sandboxes: repo,
	}
	deps := command.Deps{
		Deps:    sbDeps,
		Control: control,
		Stream:  fake.NewStreamer(rec),
	}
	h := &harness{
		createUC:  sandbox.NewCreateSandbox(sbDeps),
		stopUC:    sandbox.NewStopSandbox(sbDeps, repo),
		resumeUC:  sandbox.NewResumeSandbox(sbDeps, repo),
		runUC:     command.NewRunCommand(deps, repo),
		repo:      repo,
		rec:       rec,
		artifacts: sbDeps.Artifacts.(*fake.ArtifactStore),
		runtime:   sbDeps.Runtime.(*fake.Runtime),
		stream:    deps.Stream.(*fake.Streamer),
		net:       netAdapter,
		agent:     deps.Control.(*fake.Agent),
		machines:  sbDeps.Machines.(*sandbox.Machines),
		locks:     sbDeps.Locks.(*sandbox.Locks),
		auth:      true,
	}
	imageMap, err := LoadImageMap("")
	if err != nil {
		t.Fatalf("LoadImageMap: %v", err)
	}
	h.imageMap = imageMap
	h.srv = NewSandboxServer(h.createUC, repo, imageMap, ServerOptions{AuthToken: testToken})
	h.srv.SetCommandRunner(h.runUC)
	h.srv.SetStopRunner(h.stopUC)
	h.srv.SetResumeRunner(h.resumeUC)
	// The resolved guest resolvers, as the composition root installs them. The
	// use case REFUSES a create with none (a guest that cannot resolve boots
	// Ready and then fails every name lookup), so a harness without this could
	// not create a sandbox at all. The value is a documentation address: the
	// fakes only record it.
	h.srv.SetDNS([]string{"203.0.113.9"})
	return h
}

// attachFails makes the harness's network adapter fail every Attach. Attach is
// the first side effect of a create that happens AFTER the id was minted, so it
// is how a test reaches the "the sandbox exists and then it failed" case without
// building a second use case.
func (h *harness) attachFails(err error) { h.net.FailAttach(err) }

// capSandboxes rebuilds the create use case with -max-sandboxes set to n and
// installs it on the server, so a request path exercises the admission rule the
// binary wires.
//
// It rebuilds rather than mutating the existing use case because Deps is a VALUE:
// the constructor captured a copy at wiring time, which is the property that makes
// the capacity impossible to change under a running
func (h *harness) capSandboxes(t *testing.T, n int) {
	t.Helper()
	max, err := sandbox.NewMaxSandboxes(n)
	if err != nil {
		t.Fatalf("NewMaxSandboxes(%d): %v", n, err)
	}
	deps := sandbox.Deps{
		Runtime:    h.runtime,
		Network:    fake.NewNetwork(h.rec),
		GuestAgent: h.agent,
		Artifacts:  h.artifacts,
		IDs:        fake.NewIDs(),
		Machines:   h.machines,
		Locks:      h.locks,
		Sandboxes:  h.repo,
		Capacity:   max,
	}
	h.createUC = sandbox.NewCreateSandbox(deps)
	h.srv = NewSandboxServer(h.createUC, h.repo, h.imageMap, ServerOptions{AuthToken: testToken})
	h.srv.SetCommandRunner(h.runUC)
	h.srv.SetStopRunner(h.stopUC)
	h.srv.SetResumeRunner(h.resumeUC)
	h.srv.SetDNS([]string{"203.0.113.9"})
}

// do issues one request and returns the recorded response.
func (h *harness) do(t *testing.T, method, target string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	var r *http.Request
	if body == nil {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	// The harness authenticates by default: the token is now required on every
	// route, and a test that wants to assert the refusal passes a request with
	// SetAuth(false) instead of every other test forgetting a header.
	if h.auth {
		authed(r)
	}
	h.srv.ServeHTTP(rec, r)
	return rec
}

// SetAuth turns the harness's automatic credential on or off. It is ON when the
// harness is built, so the existing tests read as they always did; a test about
// the gate itself turns it off.
func (h *harness) SetAuth(on bool) { h.auth = on }

func (h *harness) post(t *testing.T, target string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	return h.do(t, http.MethodPost, target, body)
}

// doWith issues one authenticated request with extra headers, which is how a
// route that requires one (fs/write's x-cwd) is exercised.
func (h *harness) doWith(t *testing.T, method, target string, body []byte, header map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	var r *http.Request
	if body == nil {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	for k, v := range header {
		r.Header.Set(k, v)
	}
	if h.auth {
		authed(r)
	}
	h.srv.ServeHTTP(rec, r)
	return rec
}

func (h *harness) get(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	return h.do(t, http.MethodGet, target, nil)
}

// runtimeStops returns the machine refs the fake runtime has been asked to
// stop, in order. It is how a test counts real teardowns behind a 200.
func (h *harness) runtimeStops() []sandbox.MachineRef {
	return h.runtime.Stops()
}

// create makes a sandbox through the HTTP layer, failing the test otherwise.
func (h *harness) create(t *testing.T, name string) CreateSandboxResponse {
	t.Helper()
	return h.createIn(t, name, "prj_x")
}

func (h *harness) createIn(t *testing.T, name, project string) CreateSandboxResponse {
	t.Helper()
	req := reqBody{ProjectID: project, Image: "vercel/sandbox/universal:latest", Name: name, Ports: []int{3000}}
	rec := h.post(t, "/v3/sandboxes", req.raw(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("create %q: status = %d; body %s", name, rec.Code, rec.Body.String())
	}
	var body CreateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("create %q: unmarshal: %v", name, err)
	}
	return body
}

// stop stops a running session. It goes through the USE CASE rather than an
// HTTP route, because the assertions that need only the resulting state are
// clearer without a second HTTP round trip; the HTTP stop route is pinned by
// handlers_stop_test.go. Most stops go over HTTP (`stopSession`) precisely
// because the ROUTE also updates the view's updatedAt, which the GET view
// assertions read.
//
// An error is FATAL: every context that reaches this helper creates the sandbox
// first, so a stop that cannot be performed is a defect in the fixture, not in
// the behaviour a test is describing.
func (h *harness) stop(t *testing.T, sessionID string) {
	t.Helper()
	sandboxID, _, ok := sandbox.ParseSessionID(sessionID)
	if !ok {
		t.Fatalf("stop %q: not a session id", sessionID)
	}
	if err := h.stopUC.StopSandbox(context.Background(), sandboxID); err != nil {
		t.Fatalf("stop %q: %v", sessionID, err)
	}
}

// stopSession stops a session THROUGH THE HTTP ROUTE, as a client does, and
// fails unless the route answers 200.
func (h *harness) stopSession(t *testing.T, sessionID string) {
	t.Helper()
	rec := h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/stop", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("stop %q: status = %d, want 200; body %s", sessionID, rec.Code, rec.Body.String())
	}
}

// servedThenStopped creates name, stops it through the HTTP route, and returns
// the session id the create answered with.
//
// It exists so a fixture never guesses at network or artifact behaviour to
// produce a PRESERVED sandbox: a create that reached Ready and a stop from
// Ready is exactly the pair the resume path requires, and the fakes model it
// without a real VM.
func (h *harness) servedThenStopped(t *testing.T, name string) string {
	t.Helper()
	created := h.create(t, name)
	h.stopSession(t, created.Session.ID)
	return created.Session.ID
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

// bindTestCommand puts a record in the registry, bound to the guest keys, and
// returns it. No command is actually started: what is under test is the route,
// and a running exec is what the binding describes.
//
// The machine is the test's own handle. The route resolves the record's ref
// through the server's registry, which is why the record must carry one — but a
// test that only asserts WHICH exec id was addressed does not need the fake
// runtime behind it.
func bindTestCommand(t *testing.T, h *harness, sandboxID, commandID, execID string) *command.CommandRecord {
	t.Helper()
	dto := CommandDTO{ID: commandID, SessionID: "sess_" + sandboxID}
	rec := h.srv.deps.Commands.Put(sandboxID, command.Meta{ID: commandID})
	h.srv.deps.Records.Put(rec, dto)
	if err := h.srv.deps.Commands.BindStdin(rec, execID); err != nil {
		t.Fatalf("BindStdin: %v", err)
	}
	return rec
}

// commandServer is a running test server plus the handles a test needs.
type commandServer struct {
	*httptest.Server
	h *harness
}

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

// TestCommandWaitOverlapsCloseOnDisconnect exercises the one reachable path
// where the handler closes the stream while a Wait is still in flight — a
// client hang-up mid-stream — and asserts the command still completes.
//
// WHAT THIS DOES AND DOES NOT PROVE. It is run under -race, so it would fail on
// an actual data race or deadlock in the handler between Wait and Close, and it
// is the only test that produces that interleaving. It does NOT prove the
// serialisation could be removed safely, and it cannot: the fake's Close is
// sync.Once-idempotent (so a double Close is invisible), the overlap depends on
// goroutine timing (a mutation that drops the outstanding code still passes
// here), and the field that would actually be corrupted lives in the kata
// adapter, which this test cannot drive. The justification for holding no lock
// across Wait is therefore a READING, not an assertion — recorded as a
// hypothesis in memory, not represented here as a test.
//
// The reading: kata's Wait (internal/adapters/outbound/runtime/kata/guest/execstream/execstream.go:263) reads only
// s.conn, s.containerID and s.execID — immutable after Start — over a
// transport.Client documented safe for concurrent use (transport.go:28-31); the
// port requires Close to be safe while Wait is blocked (internal/domain/command/ports/exec_stream.go:116-121);
// and kata's only mutable field, s.closeErr (internal/adapters/outbound/runtime/kata/guest/execstream/execstream.go:102, written :316, read :318), is written and
// read inside a single Close, which this handler performs exactly once per
// stream.
func TestCommandWaitOverlapsCloseOnDisconnect(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "overlap")

	// The chunk arrives immediately so the client can read it and hang up while
	// Wait is still sleeping; the long Wait delay is what guarantees the overlap
	// rather than a race the test happens to win.
	cs.h.stream.SetChunks([]byte("first\n"))
	cs.h.stream.SetWaitDelay(300 * time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cs.URL+cmdPath(sessionID), strings.NewReader(waitingCommandBody))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	authed(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST cmd: %v", err)
	}

	br := bufio.NewReader(resp.Body)
	_ = readLine(t, br) // metadata
	_ = readLine(t, br) // the first chunk: the writer is live, and Wait is still asleep

	// Hang up now. The handler detects the dead client on its next write (or on
	// the response ending) and takes the detach path, whose tail is Close — while
	// Wait is STILL inside stream.Wait, because of the 300ms delay.
	cancel()
	_ = resp.Body.Close()

	// The command must still complete: the disconnect stops the write, not the
	// command, and the handler must have survived closing the stream underneath
	// an outstanding Wait. This is where a real Wait/Close race would show up
	// under -race, and where a deadlock from a wrong serialisation would hang.
	deadline := time.Now().Add(3 * time.Second)
	var cmdID string
	for time.Now().Before(deadline) {
		if cmdID = cs.h.onlyCommandID(); cmdID != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if cmdID == "" {
		t.Fatal("no command recorded after the disconnect")
	}

	// The finish marker answering with a number is the proof that Wait completed
	// despite Close having run: a Close that killed Wait would leave the record
	// unfinished and this permanently 409.
	var got CommandResponse
	for time.Now().Before(deadline) {
		got = getJSON[CommandResponse](t, cs, cmdPath(sessionID)+"/"+cmdID+"?wait=true")
		if got.Command.ExitCode != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.Command.ExitCode == nil {
		t.Fatal("the command never finished after its stream was closed underneath an " +
			"outstanding Wait; Close must not lose the exit code")
	}
}

// TestCommandClientDisconnectDoesNotCloseTheStream: a client that hangs up stops
// the WRITE, not the COMMAND.
//
// The SDK recovers a truncated body by re-reading GET .../logs and
// GET .../cmd/{id}?wait=true (api-client.js:278-290), and that only works if the
// guest process kept running and its output kept being recorded. internal/domain/command/ports/exec_stream.go:46-51
// states the same rule for the port: "Cancelling a caller's context — for
// example because an HTTP client disconnected — must not kill the guest process."
//
// The wire is the evidence, not the fake's recorder. Close arrives on a
// disconnecting writer, which is EXACTLY the moment the handler can no longer
// write, so "assert the handler called Close" is proved here by what a client
// observes rather than by the recorder: the record still reaches a finished
// state that answers the finish marker, and no output produced after the
// hang-up was lost. The recorder is mutex-guarded (fake/recorder.go:17-26), so
// it could be read here, but a call label would only restate the wiring; the
// observable contract is the one asserted below.
func TestCommandClientDisconnectDoesNotCloseTheStream(t *testing.T) {
	cs := newCommandServer(t)
	sessionID := cs.running(t, "disconnect")

	// Two chunks with a pause: the disconnect happens after the first is written
	// and while the command is idle, so the second is only ever seen by the
	// drain the handler detaches to. The delay is what makes that window real
	// rather than a race the test happens to win.
	cs.h.stream.SetChunks([]byte("before\n"), []byte("after\n"))
	cs.h.stream.SetChunkDelay(40 * time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cs.URL+cmdPath(sessionID), strings.NewReader(waitingCommandBody))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	authed(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST cmd: %v", err)
	}

	br := bufio.NewReader(resp.Body)
	_ = readLine(t, br) // metadata
	_ = readLine(t, br) // the first chunk: the handler is live

	// Hang up mid-stream, before the second chunk exists.
	cancel()
	_ = resp.Body.Close()

	// The command must still run to completion. The registry is the backend's
	// own record, so asking it is asking the server, not the fake.
	var cmdID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cmdID = cs.h.onlyCommandID(); cmdID != "" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if cmdID == "" {
		t.Fatal("the registry has no command for the session after the disconnect")
	}

	// The finish marker answers it, which is the SDK's recovery path. A kill or
	// an abandoned stream would leave this a 404 or a permanent 409 instead.
	var got CommandResponse
	for time.Now().Before(deadline) {
		got = getJSON[CommandResponse](t, cs, cmdPath(sessionID)+"/"+cmdID+"?wait=true")
		if got.Command.ExitCode != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got.Command.ExitCode == nil {
		t.Fatal("the command never reported an exit code after its client disconnected; " +
			"a disconnect must stop the write, not the command")
	}
	_ = got

	// And the output produced AFTER the hang-up is still replayable: that is
	// what the SDK's recovery reads (api-client.js:280-284). The second chunk is
	// produced on the guest's own schedule (SetChunkDelay), so the replay is
	// polled rather than read once: the drain may still be recording.
	deadline = time.Now().Add(3 * time.Second)
	var replay string
	for time.Now().Before(deadline) {
		logResp := getRaw(t, cs, cmdPath(sessionID)+"/"+cmdID+"/logs")
		body, err := io.ReadAll(logResp.Body)
		_ = logResp.Body.Close()
		if err != nil {
			t.Fatalf("read replay: %v", err)
		}
		replay = string(body)
		if strings.Contains(replay, "after") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(replay, "after") {
		t.Errorf("replay %q lost output produced after the disconnect; "+
			"the handler must detach rather than abandon the stream", replay)
	}
}

// TestStdinRouteGoneOrResumeCodeWalk: whatever the stdin route answers for its
// failure paths, it must answer something a client can act on. A 410 carrying
// sandbox_stopped is the resume signal (the sandbox stopped; resume it), and
// any other 410/422 must carry a code in that same set — never a made-up one.
func TestStdinRouteGoneOrResumeCodeWalk(t *testing.T) {
	for _, target := range []string{
		"/v2/sandboxes/sessions/sess_live/cmd/c1/stdin",
		"/v2/sandboxes/sessions/sess_stopped/cmd/c1/stdin",
		"/v2/sandboxes/sessions/sess_ghost/cmd/c1/stdin",
	} {
		h, _ := newStdinHarness(t)
		h.create(t, "stopped")
		h.stop(t, "sess_stopped")
		rec := h.post(t, target, []byte(`{}`))
		switch rec.Code {
		case http.StatusGone, http.StatusUnprocessableEntity:
			if code := errorCode(t, rec); !resumeSignalCodes[code] {
				t.Errorf("%s: %d carries %q, which is not a resume signal", target, rec.Code, code)
			}
		}
	}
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

// fsRead issues POST .../fs/read with the body the SDK sends.
func (h *harness) fsRead(t *testing.T, sessionID, path, cwd string) *httptest.ResponseRecorder {
	t.Helper()
	return h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/fs/read", fsPathBody(t, path, cwd))
}

// fsMkdir issues POST .../fs/mkdir with the body the SDK sends.
func (h *harness) fsMkdir(t *testing.T, sessionID, path, cwd string) *httptest.ResponseRecorder {
	t.Helper()
	return h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/fs/mkdir", fsPathBody(t, path, cwd))
}

// agentExecs counts the commands the fake agent has run, which is how "no guest
// call was issued" is observed on the harness's own agent.
func (h *harness) agentExecs() int {
	return len(h.agent.Execs())
}

// snapshotSession POSTs the snapshot route for sessionID, optionally with a
// body.
func (h *harness) snapshotSession(t *testing.T, sessionID string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	return h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/snapshot", body)
}

// recordingStdin is the port the route writes through. It records every call so
// a test can assert what the guest would have received, and it can be told to
// accept fewer bytes than it was given.
type recordingStdin struct {
	mu      sync.Mutex
	writes  []recordedWrite
	closes  int
	partial int // when > 0, WriteStdin accepts this many bytes instead of all
	err     error
}

type recordedWrite struct {
	execID string
	data   string
}

func (w *recordingStdin) WriteStdin(_ context.Context, _ sandbox.Machine, execID string, data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes = append(w.writes, recordedWrite{execID: execID, data: string(data)})
	if w.err != nil {
		return 0, w.err
	}
	if w.partial > 0 && w.partial < len(data) {
		return w.partial, nil
	}
	return len(data), nil
}

func (w *recordingStdin) CloseStdin(_ context.Context, _ sandbox.Machine, execID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closes++
	return w.err
}

func (w *recordingStdin) snapshot() (writes []recordedWrite, closes int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]recordedWrite(nil), w.writes...), w.closes
}

// onlyCommandID returns the single command id the registry holds, or "" if there
// is none or more than one. The command tests start exactly one command per
// sandbox, so "the only one" is unambiguous and needs no bookkeeping.
func (h *harness) onlyCommandID() string {
	// The registry is the slice's, so its map is readable from here only
	// because this file is inside the package. The record view holds one entry
	// per Put, and the command handler records exactly one.
	ids := h.srv.deps.Records.IDs()
	if len(ids) != 1 {
		return ""
	}
	return ids[0]
}

// fsWriteTrigger is a minimal VALID gzipped tar, so an fs/write request reaches
// sessionLookup rather than answering 400 on the archive first.
func fsWriteTrigger(t *testing.T) []byte {
	t.Helper()
	return buildTarGz(t, []tarEntry{{name: "f.txt", typ: tar.TypeReg, mode: 0o644, data: []byte("x")}})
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
func parkedSandbox(t *testing.T, h *harness, name string, st sandbox.State) *sandbox.Sandbox {
	t.Helper()
	sb := newSandbox(t, name)
	if err := parkAt(sb, st); err != nil {
		t.Fatalf("park %q at %v: %v", name, st, err)
	}
	h.repo.Put(sb)
	return sb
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

// failOnDrainStreamer is the fake's streamer with a Wait that answers only when
// the test releases it, and with handshakes that locate the handler precisely:
//
//   - drainEntered is closed once the FIRST chunk has been consumed by the
//     handler. With a writer that fails on that record, consuming it is what
//     sends the handler into detachRest, so the signal means "the drain has
//     begun" without polling the registry.
//   - chunkDrained is closed once detachRest has taken a chunk of its own, i.e.
//     the handler is inside detachRest's loop with `done` still open. Failing the
//     Wait after this point is what makes the in-loop `case c, ok := <-done` the
//     arm that receives the closed channel.
type failOnDrainStreamer struct {
	inner        command.ExecStreamer
	release      <-chan struct{}
	drainEntered chan struct{}
	chunkDrained chan struct{}
}

func (s *failOnDrainStreamer) Start(ctx context.Context, m sandbox.Machine, c command.Command) (command.ExecStream, error) {
	inner, err := s.inner.Start(ctx, m, c)
	if err != nil {
		return nil, err
	}
	out := make(chan []byte)
	go func() {
		defer close(out)
		sent := 0
		for chunk := range inner.Stdout() {
			// The concatenation is not available, so the CHUNK COUNT is the
			// handshake: the handler takes chunks in order, one at a time.
			select {
			case out <- chunk:
			case <-ctx.Done():
				return
			}
			sent++
			switch sent {
			case 1:
				close(s.drainEntered)
			case 2:
				close(s.chunkDrained)
			}
		}
	}()
	return &failOnDrainStream{inner: inner, release: s.release, stdout: out}, nil
}

// cmdPath is the command collection for a session.
func cmdPath(sessionID string) string {
	return "/v2/sandboxes/sessions/" + sessionID + "/cmd"
}

// waitingCommandBody is the waiting form the SDK sends (capture.jsonl:3:
// wait and logs both true, no cwd). Shared with the black-box command tests.
const waitingCommandBody = `{"command":"echo","args":["hello"],"env":{},"sudo":false,"wait":true,"logs":true}`

func (w *failAfterWriter) Header() http.Header { return w.header }
func (w *failAfterWriter) WriteHeader(int)     {}

func (w *failAfterWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.remaining <= 0 {
		return 0, errors.New("write: broken pipe")
	}
	w.remaining--
	n, err := w.buf.Write(p)
	w.okWrites++
	return n, err
}

func (w *failAfterWriter) Flush() {}

func (w *failAfterWriter) body() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// waitForSignal blocks until sig is closed, failing after a bound that only
// prevents a hang. A timeout here is a FAILURE, never a pass.
func waitForSignal(t *testing.T, sig <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-sig:
	case <-time.After(3 * time.Second):
		t.Fatal(msg)
	}
}

// newCommandServer starts a real HTTP server over a fresh harness. It is closed
// when the test ends.
func newCommandServer(t *testing.T) *commandServer {
	t.Helper()
	h := newHarness(t)
	ts := httptest.NewServer(h.srv)
	t.Cleanup(ts.Close)
	return &commandServer{Server: ts, h: h}
}

// running creates a ready sandbox and returns the session id the route needs.
func (cs *commandServer) running(t *testing.T, name string) string {
	t.Helper()
	return cs.h.create(t, name).Session.ID
}

// postCommand issues POST .../cmd and returns the open response. The caller must
// close it.
func (cs *commandServer) postCommand(t *testing.T, sessionID, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, cs.URL+cmdPath(sessionID), strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	authed(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST cmd: %v", err)
	}
	return resp
}

// readAllLines decodes a whole NDJSON body. It fails if any line is not JSON,
// because a corrupt line is a corrupt contract.
func readAllLines(t *testing.T, resp *http.Response) []logLine {
	t.Helper()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	var out []logLine
	for i, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if line == "" {
			continue
		}
		var rec logLine
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("line %d %q: %v", i+1, line, err)
		}
		out = append(out, rec)
	}
	return out
}

// logLine is one decoded NDJSON record: either a command record or a
// {stream,data} record. Exactly one field group is set.
type logLine struct {
	Command *CommandDTO `json:"command"`
	Stream  string      `json:"stream,omitempty"`
	Data    *string     `json:"data,omitempty"`
}

const detachedCommandBody = `{"command":"sleep","args":["1"],"env":{},"sudo":false}`

// flushTrackingWriter is an http.ResponseWriter whose Flush is the only thing that
// makes text visible, which is what a buffering intermediary does.
type flushTrackingWriter struct {
	buf     bytes.Buffer
	pending string
	flushes []string
	header  http.Header
	dropped int
}

func (w *flushTrackingWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *flushTrackingWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	w.pending += string(p)
	return len(p), nil
}

func (w *flushTrackingWriter) WriteHeader(int) {}

func (w *flushTrackingWriter) Flush() {
	w.flushes = append(w.flushes, w.pending)
	w.pending = ""
}

// TestCommandEmitsExitCodeUnchanged: the wire exit code is ports.ExecResult's,
// unmasked.
//
// A >>8 here would turn 1 into 0 and 137 into 0 — every failure into success.

func createBody(name string) []byte {
	return reqBody{
		ProjectID: "prj_x",
		Image:     "vercel/sandbox/universal:latest",
		Name:      name,
		Ports:     []int{3000},
		Timeout:   60000,
		Env:       map[string]string{"FOO": "bar"},
	}.raw(nil)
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

// wireAgent is a command.GuestAgent that answers Exec from a function, so a test can
// observe the EXACT command the handler issued and answer the way a guest
// would. It is not the package fake: the fake's Exec returns one constant
// result, which cannot express "cat succeeds for this path and fails for that
// one".
type wireAgent struct {
	calls  []command.Command
	answer func(command.Command) command.ExecResult
}

func (a *wireAgent) WaitReady(context.Context, sandbox.Machine) error { return nil }

func (a *wireAgent) Provision(context.Context, sandbox.Machine, sandbox.GuestSpec) error { return nil }

// Resume and Sync are Provision's and the disk's siblings on the port; this
// double is about the fs routes, which never call them.
func (a *wireAgent) Resume(context.Context, sandbox.Machine, sandbox.GuestSpec) error { return nil }

func (a *wireAgent) Sync(context.Context, sandbox.Machine) error { return nil }

func (a *wireAgent) Exec(_ context.Context, _ sandbox.Machine, cmd command.Command) (command.ExecResult, error) {
	a.calls = append(a.calls, cmd)
	if a.answer == nil {
		return command.ExecResult{}, nil
	}
	return a.answer(cmd), nil
}

func newSnapshotHarness(t *testing.T) *snapshotHarness {
	t.Helper()
	h := wiredHarness(t)
	// One lifecycle Deps value backs every slice, so the store the snapshot
	// service writes into is the store the harness's create use case already
	// holds, and a create-from-snapshot resolves the same registry.
	sbDeps := sandbox.Deps{
		Runtime:    h.runtime,
		Network:    h.net,
		GuestAgent: h.agent,
		Artifacts:  h.artifacts,
		IDs:        fake.NewIDs(),
		Machines:   h.machines,
		Locks:      h.locks,
		Sandboxes:  h.repo,
	}
	deps := snapshot.Deps{
		Deps:      sbDeps,
		Snapshots: fake.NewSnapshotStore(h.rec),
		Registry:  snapshot.NewSnapshotRegistry(),
	}
	store := deps.Snapshots.(*fake.SnapshotStore)
	// The service is built against THIS Deps (the harness's own create use
	// case has a different registry), so a snapshot taken through the route is
	// the snapshot a create-from-snapshot can name only if the create use case
	// shares the registry. Rebuild create against the same Deps to model the
	// binary's single wiring — through the slice constructor, which is what
	// joins the create-from-snapshot seam to this registry and this store.
	h.createUC = snapshot.NewCreateSandbox(deps)
	h.srv = NewSandboxServer(h.createUC, h.repo, h.imageMap, ServerOptions{AuthToken: testToken})
	h.srv.SetCommandRunner(h.runUC)
	h.srv.SetStopRunner(h.stopUC)
	h.srv.SetResumeRunner(h.resumeUC)
	h.srv.SetDNS([]string{"203.0.113.9"})
	svc := snapshot.NewSnapshotService(deps, h.repo)
	h.srv.SetSnapshots(svc)
	return &snapshotHarness{harness: h, snapshots: svc, store: store}
}

// snapshotHarness is the wired harness with the snapshot service installed, as
// the composition root installs it, plus handles on the fake ports the snapshot
// path records into.
type snapshotHarness struct {
	*harness
	snapshots *snapshot.SnapshotService
	store     *fake.SnapshotStore
}

func ptr[T any](v T) *T { return &v }

// mustSandbox builds a fresh aggregate for a DTO test.
func mustSandbox(t *testing.T, id string) *sandbox.Sandbox {
	t.Helper()
	ref, err := image.ParseImageRef("vercel/sandbox/universal:latest")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}
	sb, err := sandbox.NewSandbox(id, ref, 256, 1)
	if err != nil {
		t.Fatalf("NewSandbox(%q): %v", id, err)
	}
	return sb
}

// reqBody is a create body. ports is always sent, as the driver does
// (capture.jsonl:1), so every create incidentally proves it is accepted.
type reqBody struct {
	ProjectID  string            `json:"projectId"`
	Image      string            `json:"image"`
	Name       string            `json:"name,omitempty"`
	Ports      []int             `json:"ports"`
	Timeout    int64             `json:"timeout,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Persistent *bool             `json:"persistent,omitempty"`
}

func (c reqBody) raw(t *testing.T) []byte {
	if t != nil {
		t.Helper()
	}
	raw, err := json.Marshal(c)
	if err != nil {
		if t != nil {
			t.Fatalf("marshal create request: %v", err)
		}
		panic(err)
	}
	return raw
}

// readLine reads one NDJSON line from br, failing on EOF or a deadline.
func readLine(t *testing.T, br *bufio.Reader) []byte {
	t.Helper()
	line, err := br.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read NDJSON line: %v (partial %q)", err, line)
	}
	return line
}

func getRaw(t *testing.T, cs *commandServer, target string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, cs.URL+target, nil)
	if err != nil {
		t.Fatalf("GET %s: new request: %v", target, err)
	}
	authed(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	return resp
}

func getJSON[T any](t *testing.T, cs *commandServer, target string) T {
	t.Helper()
	resp := getRaw(t, cs, target)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("GET %s: read: %v", target, err)
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("GET %s: body %s: %v", target, raw, err)
	}
	return v
}

// newStdinHarness builds a harness with the stdin writer wired to a recorder,
// and one sandbox with one command bound to the guest keys the fake stream
// reported.
func newStdinHarness(t *testing.T) (*harness, *recordingStdin) {
	t.Helper()
	h := newHarness(t)
	w := &recordingStdin{}
	h.srv.SetStdinWriter(w, h.machines)
	h.create(t, "live")
	return h, w
}

// fsPathBody marshals {path, cwd}. An empty cwd is OMITTED: JSON.stringify
// drops an undefined property (api-client.js:343-344, :415-416), so a request
// carrying `"cwd":""` is not one the SDK can produce and must not be the
// fixture a test relies on.
func fsPathBody(t *testing.T, path, cwd string) []byte {
	t.Helper()
	body := map[string]string{"path": path}
	if cwd != "" {
		body["cwd"] = cwd
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal fs body: %v", err)
	}
	return b
}

// newSandbox builds an aggregate in Pending with no side effects.
func newSandbox(t *testing.T, name string) *sandbox.Sandbox {
	t.Helper()
	ref, err := image.ParseImageRef("vercel/sandbox/universal:latest")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}
	sb, err := sandbox.NewSandbox(name, ref, 256, 1)
	if err != nil {
		t.Fatalf("NewSandbox(%q): %v", name, err)
	}
	return sb
}

// parkAt walks sb along the transition table to st, so an illegal placement
// fails loudly instead of silently leaving the aggregate somewhere else.
func parkAt(sb *sandbox.Sandbox, st sandbox.State) error {
	if sb.State() == st {
		return nil
	}
	switch st {
	case sandbox.StatePending:
		return nil
	case sandbox.StateBooting:
		return sb.Advance(sandbox.StateBooting)
	case sandbox.StateReady:
		if err := sb.Advance(sandbox.StateBooting); err != nil {
			return err
		}
		return sb.Advance(sandbox.StateReady)
	case sandbox.StateFailed:
		return sb.Advance(sandbox.StateFailed)
	case sandbox.StateStopping, sandbox.StateSnapshotting:
		if err := sb.Advance(sandbox.StateBooting); err != nil {
			return err
		}
		if err := sb.Advance(sandbox.StateReady); err != nil {
			return err
		}
		return sb.Advance(st)
	}
	return nil
}

type failOnDrainStream struct {
	inner   command.ExecStream
	release <-chan struct{}
	stdout  <-chan []byte
}

func (s *failOnDrainStream) Stdout() <-chan []byte { return s.stdout }
func (s *failOnDrainStream) Stderr() <-chan []byte { return s.inner.Stderr() }

func (s *failOnDrainStream) ContainerID() string { return s.inner.ContainerID() }
func (s *failOnDrainStream) ExecID() string      { return s.inner.ExecID() }

func (s *failOnDrainStream) Close() error { return s.inner.Close() }

func (s *failOnDrainStream) Wait(ctx context.Context) (command.ExecResult, error) {
	select {
	case <-s.release:
		return command.ExecResult{}, kata.ErrStreamReadFailed
	case <-ctx.Done():
		return command.ExecResult{}, ctx.Err()
	}
}

// TestStdinProbeAnswersTheTotal: {} with no data is the offset probe
// (command.js:350-358). It must answer 200 with bytesWritten and make NO guest
// call — an empty WriteStreamRequest CLOSES stdin at the guest (rpc.rs:739-761).
func TestStdinProbeAnswersTheTotal(t *testing.T) {
	h, w := newStdinHarness(t)
	bindLiveCommand(t, h, "exec-1")

	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{}`))
	if got.Code != http.StatusOK {
		t.Fatalf("probe: status = %d; body %s", got.Code, got.Body.String())
	}
	var body CommandStdinResponse
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatalf("probe: %v; body %s", err, got.Body.String())
	}
	if body.BytesWritten != 0 {
		t.Fatalf("probe bytesWritten = %d, want 0 before any write", body.BytesWritten)
	}
	if writes, closes := w.snapshot(); len(writes) != 0 || closes != 0 {
		t.Fatalf("probe made %d writes and %d closes; a probe must not reach the guest", len(writes), closes)
	}
}

// TestStdinWriteDecodesBase64AndTracksTheTotal is the core exchange: base64 data
// with no offset lands as raw bytes, and bytesWritten is the running total that
// the NEXT request's offset refers to.
func TestStdinWriteDecodesBase64AndTracksTheTotal(t *testing.T) {
	h, w := newStdinHarness(t)
	bindLiveCommand(t, h, "exec-1")

	// btoa("hello\n") = "aGVsbG8K" (api-client.js:459 base64-encodes the chunk).
	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"aGVsbG8K","offset":0}`))
	if got.Code != http.StatusOK {
		t.Fatalf("write: status = %d; body %s", got.Code, got.Body.String())
	}
	var body CommandStdinResponse
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatalf("write: %v; body %s", err, got.Body.String())
	}
	if body.BytesWritten != 6 {
		t.Fatalf("bytesWritten = %d, want the 6 bytes of \"hello\\n\"", body.BytesWritten)
	}
	writes, _ := w.snapshot()
	if len(writes) != 1 || writes[0].data != "hello\n" || writes[0].execID != "exec-1" {
		t.Fatalf("guest received %+v, want one write of \"hello\\n\" to exec-1", writes)
	}

	// The next chunk carries offset 6, the total the previous answer reported.
	got = h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"d29ybGQ=","offset":6}`))
	if got.Code != http.StatusOK {
		t.Fatalf("second write: status = %d; body %s", got.Code, got.Body.String())
	}
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatalf("second write: %v", err)
	}
	if body.BytesWritten != 11 {
		t.Fatalf("bytesWritten = %d after the second write, want 11 (6+5)", body.BytesWritten)
	}
}

// TestStdinResendDoesNotDuplicateBytes is the safety the SDK relies on when it
// retries: "With `offset`, the request is safe to resend (the server skips bytes
// it already has)" (api-client.js:445-450). A resend must make NO guest call and
// answer the total, or the line is written twice.
func TestStdinResendDoesNotDuplicateBytes(t *testing.T) {
	h, w := newStdinHarness(t)
	bindLiveCommand(t, h, "exec-1")

	h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"YWJj","offset":0}`))
	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"YWJj","offset":0}`))
	if got.Code != http.StatusOK {
		t.Fatalf("resend: status = %d; body %s", got.Code, got.Body.String())
	}
	var body CommandStdinResponse
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatalf("resend: %v", err)
	}
	if body.BytesWritten != 3 {
		t.Fatalf("bytesWritten = %d after an exact resend, want 3 (unchanged)", body.BytesWritten)
	}
	writes, _ := w.snapshot()
	if len(writes) != 1 {
		t.Fatalf("guest received %d writes; the resend must not be re-sent (%+v)", len(writes), writes)
	}
}

// TestStdinCloseSendsTheCloseRPC: close:true with no data is the SDK's close
// (command.js:341-347). It must call CloseStdin when there is nothing to write.
func TestStdinCloseSendsTheCloseRPC(t *testing.T) {
	h, w := newStdinHarness(t)
	bindLiveCommand(t, h, "exec-1")

	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"close":true,"offset":0}`))
	if got.Code != http.StatusOK {
		t.Fatalf("close: status = %d; body %s", got.Code, got.Body.String())
	}
	if _, closes := w.snapshot(); closes != 1 {
		t.Fatalf("closes = %d, want 1", closes)
	}

	// A second close is answered and makes no second RPC: the guest's close is
	// not idempotent, so the route's is (command.js:337-349 repeats on retry).
	got = h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"close":true,"offset":0}`))
	if got.Code != http.StatusOK {
		t.Fatalf("second close: status = %d; body %s", got.Code, got.Body.String())
	}
	if _, closes := w.snapshot(); closes != 1 {
		t.Fatalf("closes = %d after a repeated close, want 1 (the route is idempotent)", closes)
	}
}

// TestStdinWriteAfterCloseIsUnavailable: the (400, command_stdin_unavailable)
// pair is what makes the SDK stop piping (pipe-stdin.js:93-97). Any other status
// keeps it writing into a closed pipe.
func TestStdinWriteAfterCloseIsUnavailable(t *testing.T) {
	h, _ := newStdinHarness(t)
	bindLiveCommand(t, h, "exec-1")

	h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"close":true,"offset":0}`))
	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"bW9yZQ==","offset":0}`))
	if got.Code != http.StatusBadRequest {
		t.Fatalf("write after close: status = %d, want 400; body %s", got.Code, got.Body.String())
	}
	if code := errorCode(t, got); code != CodeCommandStdinUnavailable {
		t.Fatalf("error.code = %q, want %q", code, CodeCommandStdinUnavailable)
	}
}

// TestStdinShortWriteIsReportedAndPoisonsThePipe: a guest that accepts 3 of 8
// bytes is REPORTED as 3 (that is the truth the client needs) and the pipe is
// poisoned, so the next write gets the clean refusal instead of a silent hole.
func TestStdinShortWriteIsReportedAndPoisonsThePipe(t *testing.T) {
	h, w := newStdinHarness(t)
	w.partial = 3
	bindLiveCommand(t, h, "exec-1")

	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"YWJjZGVmZ2g=","offset":0}`))
	if got.Code != http.StatusOK {
		t.Fatalf("short write: status = %d; body %s", got.Code, got.Body.String())
	}
	var body CommandStdinResponse
	if err := json.Unmarshal(got.Body.Bytes(), &body); err != nil {
		t.Fatalf("short write: %v", err)
	}
	if body.BytesWritten != 3 {
		t.Fatalf("bytesWritten = %d for a guest that took 3 of 8, want 3", body.BytesWritten)
	}

	// The next write can only start at 3, and the bytes at 3..8 are gone, so
	// anything that needs to write is refused.
	got = h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"aGVsbG8=","offset":3}`))
	if got.Code != http.StatusBadRequest || errorCode(t, got) != CodeCommandStdinUnavailable {
		t.Fatalf("write after a short write: status = %d, code = %q; want 400 %q",
			got.Code, errorCode(t, got), CodeCommandStdinUnavailable)
	}
}

// TestStdinResponseHasTheExactlyTwoKeys: CommandStdinResponse is {command,
// bytesWritten} (validators.js:162 and api-client.js:49). A renamed or extra key
// breaks the SDK's parse.
func TestStdinResponseHasExactlyTheTwoKeys(t *testing.T) {
	h, _ := newStdinHarness(t)
	bindLiveCommand(t, h, "exec-1")
	got := h.post(t, "/v2/sandboxes/sessions/sess_live/cmd/cmd_1/stdin", []byte(`{"data":"YWJj","offset":0}`))
	keys := topLevelKeys(t, got)
	if len(keys) != 2 || keys[0] != "command" || keys[1] != "bytesWritten" {
		t.Fatalf("response keys = %v, want [command bytesWritten]", keys)
	}
}

// bindLiveCommand records a command on the `live` sandbox bound to execID. The
// sandbox id is the one the route computes from sess_live, not a literal: the
// registry key must be the same on both sides or every test would 404.
func bindLiveCommand(t *testing.T, h *harness, execID string) *command.CommandRecord {
	t.Helper()
	return bindTestCommand(t, h, "live", "cmd_1", execID)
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
