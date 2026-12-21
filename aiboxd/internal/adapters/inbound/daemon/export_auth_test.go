package daemon

import (
	"aiboxd/internal/adapters/inbound/daemon/handlers"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
	"aiboxd/internal/domain/command"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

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
