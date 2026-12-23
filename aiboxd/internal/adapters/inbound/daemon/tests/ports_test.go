package tests

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// doWithHost issues one authenticated request with an explicit Host header, so
// a test can pin the address the route URL is derived from.
func doWithHost(t *testing.T, h *harness, method, target, host string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	var r *http.Request
	if body == nil {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	r.Host = host
	authed(r)
	h.srv.ServeHTTP(rec, r)
	return rec
}

// createWithBody posts a raw create body and returns the recorder.
func createWithBody(t *testing.T, h *harness, body string) (int, string, *daemon.CreateSandboxResponse) {
	t.Helper()
	rec := h.post(t, "/v3/sandboxes", []byte(body))
	var out daemon.CreateSandboxResponse
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("create response %s: %v", rec.Body.String(), err)
		}
		return rec.Code, rec.Body.String(), &out
	}
	return rec.Code, rec.Body.String(), nil
}

func wantRoute(t *testing.T, where string, routes []daemon.RouteDTO, port int) daemon.RouteDTO {
	t.Helper()
	for _, r := range routes {
		if r.DHCPort == port {
			if r.URL == "" {
				t.Errorf("%s: route for port %d has empty url", where, port)
			}
			if r.Subdomain == "" {
				t.Errorf("%s: route for port %d has empty subdomain", where, port)
			}
			return r
		}
	}
	t.Fatalf("%s: routes = %v, want an entry for port %d", where, routes, port)
	return daemon.RouteDTO{}
}

// TestCreatePortsReturnsRoute: create accepts ports and answers a route per
// requested port (validators.js:113-117: url, subdomain, port), with the url
// derived from the request's own host and transport.
func TestCreatePortsReturnsRoute(t *testing.T) {
	h := newHarness(t)
	code, raw, body := createWithBody(t, h,
		`{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"ports-one","ports":[3000]}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", code, raw)
	}
	if len(body.Routes) != 1 {
		t.Fatalf("routes = %v, want one entry for port 3000", body.Routes)
	}
	r := wantRoute(t, "create", body.Routes, 3000)
	if !strings.HasPrefix(r.URL, "http://") {
		t.Errorf("route.url = %q, want the request scheme and host", r.URL)
	}
	if r.Subdomain != "ports-one-3000" {
		t.Errorf("route.subdomain = %q, want ports-one-3000", r.Subdomain)
	}

	got := getSandbox(t, h, "ports-one")
	wantRoute(t, "get", got.Routes, 3000)
}

// TestCreateWithoutPortsReturnsEmptyRoutesArray: routes is still a present
// empty array when no ports were requested.
func TestCreateWithoutPortsReturnsEmptyRoutesArray(t *testing.T) {
	h := newHarness(t)
	code, raw, body := createWithBody(t, h,
		`{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"no-ports"}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", code, raw)
	}
	if body.Routes == nil || len(body.Routes) != 0 {
		t.Fatalf("routes = %v, want an empty array", body.Routes)
	}
	if !strings.Contains(raw, `"routes":[]`) {
		t.Fatalf("body %s does not contain the literal \"routes\":[]", raw)
	}
}

// TestCreateInvalidPortsIs400NamingValue: a port outside 1..65535 is refused
// with 400 naming the offending value, before any side effect.
func TestCreateInvalidPortsIs400NamingValue(t *testing.T) {
	for _, port := range []int{0, 70000, -1} {
		t.Run(strconv.Itoa(port), func(t *testing.T) {
			h := newHarness(t)
			body := `{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"bad","ports":[` +
				strconv.Itoa(port) + `]}`
			rec := h.post(t, "/v3/sandboxes", []byte(body))
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
			}
			if got := errorCode(t, rec); got != httpx.CodeBadRequest {
				t.Errorf("error.code = %q, want %q", got, httpx.CodeBadRequest)
			}
			if msg := errorMessage(t, rec); !strings.Contains(msg, strconv.Itoa(port)) {
				t.Errorf("error.message = %q, want it to name %d", msg, port)
			}
			assertNoSideEffect(t, h, "invalid port "+strconv.Itoa(port))
		})
	}
}

// TestGetReturnsRoutesForEveryRequestedPort: GET reports every declared port.
func TestGetReturnsRoutesForEveryRequestedPort(t *testing.T) {
	h := newHarness(t)
	code, raw, _ := createWithBody(t, h,
		`{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"multi","ports":[3000,8080]}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", code, raw)
	}
	got := getSandbox(t, h, "multi")
	if len(got.Routes) != 2 {
		t.Fatalf("GET routes = %v, want two entries", got.Routes)
	}
	wantRoute(t, "get", got.Routes, 3000)
	wantRoute(t, "get", got.Routes, 8080)
}

// TestForkInheritsPorts: a fork with no ports override carries the source's
// routes, and the source keeps its own.
func TestForkInheritsPorts(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "src-ports")
	h.stopSession(t, created.Session.ID)

	forked := forkSandbox(t, h, "src-ports", `{"name":"fork-ports"}`)
	if len(forked.Routes) != 1 {
		t.Fatalf("fork routes = %v, want the inherited port 3000", forked.Routes)
	}
	wantRoute(t, "fork", forked.Routes, 3000)
	wantRoute(t, "get fork", getSandbox(t, h, "fork-ports").Routes, 3000)
	wantRoute(t, "get source", getSandbox(t, h, "src-ports").Routes, 3000)
}

// TestForkOverrideReplacesPorts: an explicit ports array on the fork replaces
// the source's declaration without touching the source.
func TestForkOverrideReplacesPorts(t *testing.T) {
	h := newHarness(t)
	created := h.create(t, "src-ports")
	h.stopSession(t, created.Session.ID)

	forked := forkSandbox(t, h, "src-ports", `{"name":"fork-ports","ports":[4000,5000]}`)
	if len(forked.Routes) != 2 {
		t.Fatalf("fork routes = %v, want the overridden ports 4000 and 5000", forked.Routes)
	}
	wantRoute(t, "fork", forked.Routes, 4000)
	wantRoute(t, "fork", forked.Routes, 5000)
	for _, r := range forked.Routes {
		if r.DHCPort == 3000 {
			t.Fatalf("fork routes = %v, want the source port 3000 replaced", forked.Routes)
		}
	}
	src := getSandbox(t, h, "src-ports")
	if len(src.Routes) != 1 || src.Routes[0].DHCPort != 3000 {
		t.Fatalf("source routes = %v, want the unchanged port 3000", src.Routes)
	}
}

// TestUpdatePortsReplacesAndReturnsRoutes: PATCH accepts ports, replaces the
// declaration, answers the new routes, and GET agrees afterwards. An empty
// array clears the routes and still answers routes:[].
func TestUpdatePortsReplacesAndReturnsRoutes(t *testing.T) {
	h := newHarness(t)
	h.create(t, "upd-ports")

	rec := patchSandbox(t, h, "upd-ports", `{"ports":[4000]}`)
	wantStatus(t, rec, http.StatusOK)
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("update body %s: %v", rec.Body.String(), err)
	}
	var routes []daemon.RouteDTO
	if err := json.Unmarshal(raw["routes"], &routes); err != nil {
		t.Fatalf("update routes in %s: %v", rec.Body.String(), err)
	}
	if len(routes) != 1 {
		t.Fatalf("update routes = %v, want one entry for port 4000", routes)
	}
	wantRoute(t, "update", routes, 4000)
	got := getSandbox(t, h, "upd-ports")
	if len(got.Routes) != 1 || got.Routes[0].DHCPort != 4000 {
		t.Fatalf("GET routes after update = %v, want only port 4000", got.Routes)
	}

	rec = patchSandbox(t, h, "upd-ports", `{"ports":[]}`)
	wantStatus(t, rec, http.StatusOK)
	if raw := rec.Body.String(); !strings.Contains(raw, `"routes":[]`) {
		t.Fatalf("update body %s does not contain the literal \"routes\":[]", raw)
	}
	got = getSandbox(t, h, "upd-ports")
	if len(got.Routes) != 0 {
		t.Fatalf("GET routes after clearing = %v, want none", got.Routes)
	}
}

// TestUpdateInvalidPortsIs400NamingValue: update refuses an out-of-range port
// without changing the sandbox.
func TestUpdateInvalidPortsIs400NamingValue(t *testing.T) {
	h := newHarness(t)
	h.create(t, "upd-bad")
	before := h.get(t, "/v2/sandboxes/upd-bad?projectId=prj_x")
	wantStatus(t, before, http.StatusOK)

	rec := patchSandbox(t, h, "upd-bad", `{"ports":[70000]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "70000") {
		t.Errorf("error.message = %q, want it to name 70000", msg)
	}
	after := h.get(t, "/v2/sandboxes/upd-bad?projectId=prj_x")
	wantStatus(t, after, http.StatusOK)
	if before.Body.String() != after.Body.String() {
		t.Errorf("GET changed after a refused port update:\nbefore: %s\nafter:  %s",
			before.Body.String(), after.Body.String())
	}
}

// TestRoutesCarryTheirOwnPortInURL: each declared port gets its own url, and
// that url addresses the declared port rather than repeating the bare origin.
func TestRoutesCarryTheirOwnPortInURL(t *testing.T) {
	h := newHarness(t)
	code, raw, body := createWithBody(t, h,
		`{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"url-ports","ports":[3000,8080]}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", code, raw)
	}
	r3000 := wantRoute(t, "create", body.Routes, 3000)
	r8080 := wantRoute(t, "create", body.Routes, 8080)
	if r3000.URL == r8080.URL {
		t.Fatalf("route urls are identical (%q) for ports 3000 and 8080", r3000.URL)
	}
	if r3000.URL != "http://example.com:3000" {
		t.Errorf("route.url for port 3000 = %q, want http://example.com:3000", r3000.URL)
	}
	if r8080.URL != "http://example.com:8080" {
		t.Errorf("route.url for port 8080 = %q, want http://example.com:8080", r8080.URL)
	}
}

// TestRoutesURLReplacesHostPort: a request Host that already carries a port
// still yields a single, correct port in the route url.
func TestRoutesURLReplacesHostPort(t *testing.T) {
	h := newHarness(t)
	rec := doWithHost(t, h, http.MethodPost, "/v3/sandboxes", "127.0.0.1:18080",
		[]byte(`{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"host-port","ports":[3000]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var body daemon.CreateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("create response %s: %v", rec.Body.String(), err)
	}
	r := wantRoute(t, "create", body.Routes, 3000)
	if r.URL != "http://127.0.0.1:3000" {
		t.Errorf("route.url = %q, want http://127.0.0.1:3000", r.URL)
	}
}

// TestRoutesURLKeepsIPv6Bracketed: an IPv6 Host stays bracketed around the
// host, with the declared port replacing any port already present.
func TestRoutesURLKeepsIPv6Bracketed(t *testing.T) {
	h := newHarness(t)
	rec := doWithHost(t, h, http.MethodPost, "/v3/sandboxes", "[2001:db8::1]:9999",
		[]byte(`{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"ipv6-port","ports":[3000]}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var body daemon.CreateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("create response %s: %v", rec.Body.String(), err)
	}
	r := wantRoute(t, "create", body.Routes, 3000)
	if r.URL != "http://[2001:db8::1]:3000" {
		t.Errorf("route.url = %q, want http://[2001:db8::1]:3000", r.URL)
	}
}
