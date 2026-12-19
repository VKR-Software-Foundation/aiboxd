package httpapi

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// This file is the bearer-token gate: one shared token, required, compared in
// constant time, checked before anything dispatches.
//
// # Why these are behavioural and not a source scan
//
// The only source-shape assertion here is TestTokenComparisonIsConstantTime,
// and it exists because the property it asserts (subtle.ConstantTimeCompare is
// what runs) cannot be observed from outside: a `==` and a constant-time
// compare answer the same request identically, by design. Everything else walks
// real requests through the real dispatcher, because a mutation that exempts a
// route — or that checks auth AFTER dispatch — is invisible to any reading of
// the code that did not also run it.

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

// --- every route ------------------------------------------------------------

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

// --- missing vs wrong -------------------------------------------------------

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

// --- the scheme -------------------------------------------------------------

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

// --- before any side effect -------------------------------------------------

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
	if n := len(h.srv.views.all()); n != 0 {
		t.Errorf("%s: the view store holds %d records; a refused request must not write one", where, n)
	}
	if n := len(h.runtime.Specs()); n != 0 {
		t.Errorf("%s: the runtime booted %d machines; a refused request must not boot one", where, n)
	}
	if n := len(h.artifacts.Materialized()); n != 0 {
		t.Errorf("%s: the artifact store materialized %d images", where, n)
	}
}

// --- the code and its status ------------------------------------------------

// TestUnauthorizedCodeMapsTo401 pins the vocabulary: the code exists, it is a
// string a client can match, and statusForCode is the single place it acquires
// 401.
func TestUnauthorizedCodeMapsTo401(t *testing.T) {
	if CodeUnauthorized == "" {
		t.Fatal("CodeUnauthorized is empty")
	}
	if got := statusForCode(CodeUnauthorized); got != http.StatusUnauthorized {
		t.Fatalf("statusForCode(%q) = %d, want 401", CodeUnauthorized, got)
	}
	// The 401 must not have become a control signal: the SDK's withResume
	// retries only on 410 and the two 422 codes (sandbox.js:35-49), and a code
	// outside resumeSignalCodes must never carry one of those statuses.
	if resumeSignalCodes[CodeUnauthorized] {
		t.Fatalf("CodeUnauthorized (%q) is one of the SDK's resume codes", CodeUnauthorized)
	}
	if got := statusForCode(CodeUnauthorized); got == http.StatusGone || got == http.StatusUnprocessableEntity {
		t.Fatalf("the 401 path maps to %d; 410 and 422 are the SDK's resume signals", got)
	}
}

// --- a missing token in the server is a wiring bug --------------------------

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
		table:    h.srv.table,
		create:   h.createUC,
		repo:     h.repo,
		views:    newViewStore(),
		commands: newCommandRegistry(),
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

	// The setter refuses the same mistake loudly, so a composition root that
	// tries to install "no token" fails at that call.
	defer func() {
		if recover() == nil {
			t.Error("SetAuthToken(\"\") did not panic; an empty token is a wiring bug that " +
				"must fail at the call that expresses it")
		}
	}()
	bare.SetAuthToken("")
}

// --- the constant-time compare ---------------------------------------------

// TestTokenComparisonIsConstantTime is the one source-shape assertion in this
// file, and the choice is deliberate: a `==` and crypto/subtle's compare answer
// identically for every input, so no request can distinguish them. What can be
// checked is that the constant-time primitive is the thing on the credential
// path.
//
// It is a DIRECT code-shape assertion (an AST walk of this package's non-test
// files), not a benchmark: `==` on strings has no timing signal this machine can
// measure reliably, and a flaky timing test is a worse guarantee than checking
// that the primitive is present.
//
// # What it scopes to, and why NOT the whole package
//
// The first version of this scan flagged every `==` in the package that
// mentioned a var named `token` or `want`. That is too broad to be a check: the
// route table compares method and pattern strings with `==` legitimately, and
// `s.token == ""` is a presence check on the CONFIGURED value, not a comparison
// of the PRESENTED one. The scan therefore looks at exactly one function —
// verifyBearer, the function the test name is about — and inside it asserts:
//
//  1. subtle.ConstantTimeCompare is called, and
//  2. neither operand of any EQL/NEQ comparison there is the presented or
//     configured credential (as opposed to its len()).
//
// A mutation that replaces the ConstantTimeCompare with `configured ==
// presented` is caught by (1) and again by (2), and the len() checks that are
// allowed are untouched because they compare ints, not strings.
func TestTokenComparisonIsConstantTime(t *testing.T) {
	body := findFuncBody(t, "verifyBearer")
	if body == nil {
		t.Fatal("no verifyBearer function; the constant-time compare has no subject " +
			"(TestSecretSourcesAreTheOnesScanned pins the name)")
	}

	var (
		callsSubtle   bool
		badComparison []string
	)
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "subtle" &&
					sel.Sel.Name == "ConstantTimeCompare" {
					callsSubtle = true
				}
			}
		case *ast.BinaryExpr:
			if x.Op != token.EQL && x.Op != token.NEQ {
				return true
			}
			if isCredential(x.X) || isCredential(x.Y) {
				badComparison = append(badComparison,
					"a ==/!= in verifyBearer has the credential itself as an operand; the "+
						"comparison must be subtle.ConstantTimeCompare")
			}
		}
		return true
	})

	if !callsSubtle {
		t.Error("verifyBearer never calls crypto/subtle.ConstantTimeCompare; a shared token " +
			"compared with == leaks its prefix through timing")
	}
	for _, bad := range badComparison {
		t.Error(bad)
	}

	// The scheme compare must not be EqualFold either: the scan above is on
	// verifyBearer, so this looks at headerToken, where the scheme is decided.
	ast.Inspect(findFuncBody(t, "headerToken"), func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "strings" && sel.Sel.Name == "EqualFold" {
			// EqualFold IS correct here, and this is where that is recorded:
			// RFC 7235 makes the SCHEME case-insensitive, and the scheme is not
			// a secret — it is a fixed keyword. Any other strings comparison
			// against the CREDENTIAL would be flagged below.
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "strings" &&
			(sel.Sel.Name == "Equal" || sel.Sel.Name == "Compare" || sel.Sel.Name == "Contains") {
			if anyArgIsCredential(call) {
				t.Errorf("headerToken compares the credential with strings.%s; only the "+
					"scheme is compared there, and the credential must reach "+
					"subtle.ConstantTimeCompare untouched", sel.Sel.Name)
			}
		}
		return true
	})
}

// isCredential reports whether an expression IS the presented or configured
// token, as opposed to a length or a boolean derived from it. A bare identifier
// named `presented` or `configured` is the credential; `len(presented)` is not.
func isCredential(n ast.Node) bool {
	id, ok := n.(*ast.Ident)
	return ok && (id.Name == "presented" || id.Name == "configured")
}

// anyArgIsCredential reports whether a call passes the presented/configured
// token (not its length) as an argument.
func anyArgIsCredential(call *ast.CallExpr) bool {
	for _, a := range call.Args {
		if isCredential(a) {
			return true
		}
	}
	return false
}

// findFuncBody parses the package's non-test files and returns the body of the
// named function, or nil.
func findFuncBody(t *testing.T, name string) *ast.BlockStmt {
	t.Helper()
	for _, file := range walkNonTestGoFiles(t) {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if ok && fn.Name.Name == name && fn.Body != nil {
				return fn.Body
			}
		}
	}
	return nil
}

// TestSecretSourcesAreTheOnesScanned fails when the names the scans above rely
// on stop existing, which is what would make them pass vacuously.
func TestSecretSourcesAreTheOnesScanned(t *testing.T) {
	var declaredHdr, declaredAuth, declaredVerify, usesConstantTime bool
	for _, name := range walkNonTestGoFiles(t) {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			switch fn.Name.Name {
			case "headerToken":
				declaredHdr = fn.Recv == nil
			case "authorize":
				declaredAuth = fn.Recv != nil
			case "verifyBearer":
				declaredVerify = fn.Recv == nil
			}
		}
		// And the comparison itself really is the constant-time one.
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "subtle" &&
				sel.Sel.Name == "ConstantTimeCompare" {
				usesConstantTime = true
			}
			return true
		})
	}
	if !declaredHdr {
		t.Errorf("no headerToken function; TestTokenComparisonIsConstantTime scans for it")
	}
	if !declaredAuth {
		t.Errorf("no (*Server).authorize method; the scan assumes it is where the credential is read")
	}
	if !declaredVerify {
		t.Errorf("no verifyBearer helper; the constant-time guard has no named subject")
	}
	if !usesConstantTime {
		t.Errorf("no subtle.ConstantTimeCompare call in %v", walkNonTestGoFiles(t))
	}
}

// --- the 401 body -----------------------------------------------------------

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
