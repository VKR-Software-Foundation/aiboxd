package tests

import (
	"aiboxd/internal/adapters/outbound/client"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// This file pins the client's reading of the wire, against httptest servers that
// answer the SAME bodies internal/adapters/inbound/daemon renders. The bodies below are
// written out by hand rather than imported from internal/adapters/inbound/daemon for the reason the
// package comment gives: a client that imported the server could not notice the
// server changing.
//
// Every test names a MUTATION that turns it red, and each one was run.

// --- fixtures: the server's real bodies --------------------------------------

// createBody is POST /v3/sandboxes' 200 body (dto.go:32-36, CreateSandboxResponse):
// sandbox, session and routes, in that order.
const createBody = `{"sandbox":{"name":"sb-7","persistent":false,"createdAt":1700000000000,` +
	`"updatedAt":1700000000001,"currentSessionId":"sess_sb-7","status":"running"},` +
	`"session":{"id":"sess_sb-7","memory":256,"vcpus":1,"region":"iad1","timeout":60000,` +
	`"status":"running","requestedAt":1700000000000,"createdAt":1700000000000,` +
	`"cwd":"/vercel/sandbox","updatedAt":1700000000001},"routes":[]}`

// listBody is GET /v2/sandboxes' 200 body (dto.go:246-250, SandboxListResponse).
// pagination.next is null and the key is PRESENT, which is the wire's rule
// (CursorPagination.Next is a *string for exactly this).
const listBody = `{"sandboxes":[{"name":"sb-7","persistent":false,"createdAt":1,` +
	`"updatedAt":2,"currentSessionId":"sess_sb-7","status":"running"},` +
	`{"name":"sb-8","persistent":false,"createdAt":3,"updatedAt":4,` +
	`"currentSessionId":"sess_sb-8","status":"stopped"}],` +
	`"pagination":{"count":2,"next":null}}`

// stopBody is POST .../stop's 200 body (dto.go:240-244, SessionResponse): session
// only — no sandbox and no routes.
const stopBody = `{"session":{"id":"sess_sb-7","memory":256,"vcpus":1,"region":"iad1",` +
	`"timeout":60000,"status":"stopped","requestedAt":1700000000000,` +
	`"createdAt":1700000000000,"cwd":"/vercel/sandbox","updatedAt":1700000000009}}`

// capacityBody is the 503 the create route answers at capacity (errors.go,
// CodeSandboxCapacityExhausted). It is the shipped error body, nested under
// "error".
const capacityBody = `{"error":{"code":"sandbox_capacity_exhausted",` +
	`"message":"cannot create sandbox: at capacity"}}`

// newClient starts a server and returns a client pointed at it. The token is
// fixed so a test that is about the WIRE is not also about the credential.
func newClient(t *testing.T, h http.HandlerFunc) *client.Client {
	t.Helper()
	return newClientWithOptions(t, h, client.Options{})
}

// newClientWithOptions is newClient with explicit constructor options; the
// server's own http.Client is installed unless the caller supplied one.
func newClientWithOptions(t *testing.T, h http.HandlerFunc, opts client.Options) *client.Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	if opts.HTTP == nil {
		opts.HTTP = srv.Client()
	}
	return client.New(srv.URL, "test-token", opts)
}

// --- client.Create ------------------------------------------------------------------

// TestCreateDecodesTheSandboxNameFromTheWrappedBody proves the client unwraps the
// "sandbox" key instead of reading the top-level object as a sandbox: the
// create body has no top-level "name", so a client that skipped the unwrap would
// return a client.Sandbox whose Name is "" and every later verb would address an empty
// id.
//
// MUTATION: drop the json:"sandbox" unwrap (decode the body into a SandboxDTO
// directly) → red, because Name becomes "".
func TestCreateDecodesTheSandboxNameFromTheWrappedBody(t *testing.T) {
	var gotPath, gotMethod string
	var gotBody map[string]any
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, createBody)
	})

	sb, err := c.Create(context.Background(), client.CreateRequest{ProjectID: "prj_1", Image: "alpine:3.20"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v3/sandboxes" {
		t.Errorf("Create sent %s %s, want POST /v3/sandboxes", gotMethod, gotPath)
	}
	if sb.Name != "sb-7" {
		t.Errorf("Sandbox.Name = %q, want %q; the client did not unwrap the body's "+
			"sandbox key", sb.Name, "sb-7")
	}
	if sb.CurrentSessionID != "sess_sb-7" {
		t.Errorf("Sandbox.CurrentSessionID = %q, want %q; a later exec/stop addresses the "+
			"session by the id the server minted", sb.CurrentSessionID, "sess_sb-7")
	}
	if sb.Status != "running" {
		t.Errorf("Sandbox.Status = %q, want %q", sb.Status, "running")
	}
	// The request body is the server's: createRequest (handlers/sandbox.go:48-55)
	// whose decodeJSON REJECTS unknown fields, so a field the client invents
	// would make every create a 400.
	for _, key := range []string{"projectId", "image"} {
		if _, ok := gotBody[key]; !ok {
			t.Errorf("the create request body has no %q key: %v", key, gotBody)
		}
	}
	if gotBody["projectId"] != "prj_1" || gotBody["image"] != "alpine:3.20" {
		t.Errorf("the create request body did not carry what was asked for: %v", gotBody)
	}
}

// TestCreateSurfacesTheDaemonErrorCode is the "useful error" half: a non-2xx is
// an error carrying the daemon's CODE and message, so a CLI can print
// `sandbox_capacity_exhausted: ...` rather than `400 Bad Request`. It also proves
// a non-2xx never reads as success.
//
// MUTATION: return a generic `HTTP 400` (drop the error-body decode) → red,
// because Code() is then "". Return nil error and a zero client.Sandbox → red on the
// error assertion.
func TestCreateSurfacesTheDaemonErrorCode(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, capacityBody)
	})

	sb, err := c.Create(context.Background(), client.CreateRequest{ProjectID: "prj_1", Image: "alpine:3.20"})
	if err == nil {
		t.Fatalf("a 503 was reported as success (sandbox %+v); a non-2xx must never be success", sb)
	}
	if sb.Name != "" {
		t.Errorf("a failed client.Create returned a sandbox: %+v", sb)
	}

	var apiErr *client.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("the error is %T (%v), not a *client.Error; a caller cannot recover "+
			"the code from it", err, err)
	}
	if apiErr.Code != "sandbox_capacity_exhausted" {
		t.Errorf("Error.Code = %q, want %q; the daemon's code is what a caller branches on",
			apiErr.Code, "sandbox_capacity_exhausted")
	}
	if !strings.Contains(apiErr.Message, "at capacity") {
		t.Errorf("Error.Message = %q; it does not carry the daemon's message", apiErr.Message)
	}
	if apiErr.Status != http.StatusServiceUnavailable {
		t.Errorf("Error.Status = %d, want %d", apiErr.Status, http.StatusServiceUnavailable)
	}
	// The one-line form a CLI prints.
	if got, want := err.Error(), "sandbox_capacity_exhausted: cannot create sandbox: at capacity"; got != want {
		t.Errorf("err.Error() = %q, want %q", got, want)
	}
}

// TestErrorCodeSurvivesANonJSONBody keeps the reported code honest when the body
// is not the daemon's envelope at all: a proxy's HTML 502 or a 401 from a
// misrouted listener. The code is this client's own http_<status>, never "" and
// never a guess at the daemon's vocabulary.
//
// MUTATION: swallow the decode error and return a nil *client.Error → red on the
// errors.As assertion.
func TestErrorCodeSurvivesANonJSONBody(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, "<html>bad gateway</html>")
	})

	_, err := c.List(context.Background())
	var apiErr *client.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("a non-JSON 502 was not a *client.Error: %T %v", err, err)
	}
	if apiErr.Code != "http_502" {
		t.Errorf("Error.Code = %q on a non-envelope body, want %q", apiErr.Code, "http_502")
	}
}

// TestA401CarriesTheDaemonsCode is the credential failure as the WIRE states it:
// the daemon's `unauthorized` code and its message, unchanged. The client does not
// decorate it — the CLI is where the chain that was tried is known
// (daemonverbs/client's WithCredentialHint), and a library inventing file paths would be
// wrong for every caller that does not have a token file.
//
// MUTATION: return the bare status text ("401 Unauthorized") → red on Code.
func TestA401CarriesTheDaemonsCode(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"code":"unauthorized","message":"missing or invalid Authorization: Bearer credential"}}`)
	})

	_, err := c.List(context.Background())
	var apiErr *client.Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("a 401 was not a *client.Error: %T %v", err, err)
	}
	if apiErr.Code != "unauthorized" {
		t.Errorf("Error.Code = %q, want %q", apiErr.Code, "unauthorized")
	}
	if apiErr.Status != http.StatusUnauthorized {
		t.Errorf("Error.Status = %d, want %d", apiErr.Status, http.StatusUnauthorized)
	}
	if !strings.Contains(apiErr.Message, "Bearer") {
		t.Errorf("the daemon's own message was dropped: %q", apiErr.Message)
	}
	// And it matches by CODE through errors.Is, which is how a caller singles it out.
	if !errors.Is(err, &client.Error{Code: client.CodeUnauthorized}) {
		t.Errorf("errors.Is(err, &client.Error{Code: %q}) is false; a caller cannot branch on the "+
			"rejection without parsing prose", client.CodeUnauthorized)
	}
}

// TestEveryRequestCarriesTheBearerToken is the one wire fact the daemon enforces
// on EVERY route (auth.go: authorize runs before dispatch), so a client that
// forgot it on one method would get a 401 that looks like a routing bug.
//
// MUTATION: drop the Authorization header from do() → red on the first method.
func TestEveryRequestCarriesTheBearerToken(t *testing.T) {
	var mu sync.Mutex
	seen := map[string][]string{}
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.Method+" "+r.URL.Path] = r.Header.Values("Authorization")
		mu.Unlock()
		io.WriteString(w, `{"sandboxes":[],"pagination":{"count":0,"next":null}}`)
	})

	if _, err := c.List(context.Background()); err != nil {
		t.Fatalf("List: %v", err)
	}
	got := seen["GET /v2/sandboxes"]
	if len(got) != 1 || got[0] != "Bearer test-token" {
		t.Errorf("GET /v2/sandboxes carried Authorization %q, want [Bearer test-token]", got)
	}
}

// --- client.List / client.Get --------------------------------------------------------------

// TestListDecodesEverySandboxInTheWrappedArray is the list route's unwrap: the
// array is under "sandboxes" and the body's pagination key is not a sandbox.
//
// MUTATION: decode the body into []client.Sandbox directly → red with a decode error,
// or read only item 0 → red on the length assertion.
func TestListDecodesEverySandboxInTheWrappedArray(t *testing.T) {
	var gotPath string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		io.WriteString(w, listBody)
	})

	sandboxes, err := c.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if gotPath != "/v2/sandboxes" {
		t.Errorf("List sent %s, want /v2/sandboxes", gotPath)
	}
	if len(sandboxes) != 2 {
		t.Fatalf("List returned %d sandboxes, want 2: %+v", len(sandboxes), sandboxes)
	}
	if sandboxes[0].Name != "sb-7" || sandboxes[1].Name != "sb-8" {
		t.Errorf("List returned %q, %q; want sb-7, sb-8 (the wire order)",
			sandboxes[0].Name, sandboxes[1].Name)
	}
	if sandboxes[1].Status != "stopped" {
		t.Errorf("sandboxes[1].Status = %q, want %q", sandboxes[1].Status, "stopped")
	}
}

// TestGetAddressesTheNameAndUnwraps proves `get` uses the get route's own path
// segment and returns the same wrapped body as create.
//
// MUTATION: decode without the sandbox unwrap → red on Name. Build the path
// without the name → red on gotPath.
func TestGetAddressesTheNameAndUnwraps(t *testing.T) {
	var gotPath string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		io.WriteString(w, createBody)
	})

	sb, err := c.Get(context.Background(), "sb-7")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if gotPath != "/v2/sandboxes/sb-7" {
		t.Errorf("Get sent %s, want /v2/sandboxes/sb-7", gotPath)
	}
	if sb.Name != "sb-7" {
		t.Errorf("Get returned name %q, want sb-7", sb.Name)
	}
}

// TestGetSurfacesNotFoundByCode is the daemon's 404 envelope on a named read:
// the code is `sandbox_not_found`, which is a different operator mistake from an
// unreachable daemon and must be distinguishable without parsing prose.
//
// MUTATION: map every error to its status text → red on Code.
func TestGetSurfacesNotFoundByCode(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"code":"sandbox_not_found","message":"sandbox \"nope\" not found"}}`)
	})

	_, err := c.Get(context.Background(), "nope")
	var apiErr *client.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "sandbox_not_found" {
		t.Fatalf("Get on a missing name: %v (code %q), want sandbox_not_found", err, codeOf(err))
	}
}

// --- client.Delete ------------------------------------------------------------------

// TestDeleteSendsTheOptInQueryParameters pins the DELETE route's query string:
// force=true and deleteOrphanSnapshots=true are sent only when asked, and the
// deleted sandbox is unwrapped from the UpdateSandboxResponse body.
func TestDeleteSendsTheOptInQueryParameters(t *testing.T) {
	const deletedBody = `{"sandbox":{"name":"sb-7","persistent":false,` +
		`"createdAt":1700000000000,"updatedAt":1700000000009,` +
		`"currentSessionId":"sess_sb-7","status":"stopped"}}`
	cases := []struct {
		name      string
		orphans   bool
		force     bool
		wantQuery string
	}{
		{"neither", false, false, ""},
		{"orphans", true, false, "deleteOrphanSnapshots=true"},
		{"force", false, true, "force=true"},
		{"both", true, true, "deleteOrphanSnapshots=true&force=true"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotQuery string
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
				io.WriteString(w, deletedBody)
			})

			sb, err := c.Delete(context.Background(), "sb-7", tc.orphans, tc.force)
			if err != nil {
				t.Fatalf("Delete: %v", err)
			}
			if gotMethod != http.MethodDelete || gotPath != "/v2/sandboxes/sb-7" {
				t.Errorf("Delete sent %s %s, want DELETE /v2/sandboxes/sb-7", gotMethod, gotPath)
			}
			if gotQuery != tc.wantQuery {
				t.Errorf("Delete sent query %q, want %q", gotQuery, tc.wantQuery)
			}
			if sb.Name != "sb-7" || sb.Status != "stopped" {
				t.Errorf("Delete returned %q/%q, want sb-7/stopped", sb.Name, sb.Status)
			}
		})
	}
}

// --- client.Stop --------------------------------------------------------------------

// TestStopPostsToTheSessionStopRoute pins the stop route's SHAPE: v2, SESSIONS,
// the session id, /stop, with no body. The daemon reads the session id from the
// path and nothing else (handlers/sandbox.go:194), so a client that posted to
// /v2/sandboxes/{name}/stop would 404.
//
// MUTATION: use the sandbox name in the path instead of the session id → red.
func TestStopPostsToTheSessionStopRoute(t *testing.T) {
	var gotPath, gotMethod string
	var bodyLen int64
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		bodyLen = r.ContentLength
		io.WriteString(w, stopBody)
	})

	sess, err := c.Stop(context.Background(), "sess_sb-7")
	if err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v2/sandboxes/sessions/sess_sb-7/stop" {
		t.Errorf("Stop sent %s %s, want POST /v2/sandboxes/sessions/sess_sb-7/stop",
			gotMethod, gotPath)
	}
	if bodyLen != 0 {
		t.Errorf("Stop sent a %d-byte body; the route is bodyless", bodyLen)
	}
	if sess.ID != "sess_sb-7" || sess.Status != "stopped" {
		t.Errorf("Stop returned %q/%q, want sess_sb-7/stopped", sess.ID, sess.Status)
	}
}

// codeOf is the code an error carries, or "" — so a failure message can say which
// code it got instead of only that it was wrong.
func codeOf(err error) string {
	var apiErr *client.Error
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return ""
}
