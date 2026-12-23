package tests

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/domain/sandbox"
)

// POST /v2/sandboxes/{name}/fork is Sandbox.fork() (api-client.js:199-225,
// sandbox.js:442-483). The sourceSandbox is the path segment, projectId and
// teamId ride the query string, the body is the create body minus source,
// architecture and credentials, and the answer is SandboxAndSessionResponse
// with a REQUIRED routes array.

func forkURL(source string) string {
	return "/v2/sandboxes/" + source + "/fork?projectId=prj_x&teamId=team_x"
}

func forkSandbox(t *testing.T, h *harness, source, body string) *daemon.SandboxAndSessionResponse {
	t.Helper()
	rec := h.post(t, forkURL(source), []byte(body))
	wantStatus(t, rec, http.StatusOK)
	var out daemon.SandboxAndSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("fork response %s is not a SandboxAndSessionResponse: %v", rec.Body.String(), err)
	}
	return &out
}

func getSandbox(t *testing.T, h *harness, name string) *daemon.SandboxAndSessionResponse {
	t.Helper()
	rec := h.get(t, "/v2/sandboxes/"+name+"?projectId=prj_x")
	wantStatus(t, rec, http.StatusOK)
	var out daemon.SandboxAndSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("get %q body %s is not a SandboxAndSessionResponse: %v", name, rec.Body.String(), err)
	}
	return &out
}

// TestForkUnknownSourceIs404: the sourceSandbox path segment names no sandbox.
// The refusal is the same 404 sandbox_not_found every name route gives, with no
// record, no view and no side effect.
func TestForkUnknownSourceIs404(t *testing.T) {
	h := newHarness(t)

	rec := h.post(t, forkURL("ghost"), []byte(`{"name":"fork-1"}`))
	wantStatus(t, rec, http.StatusNotFound)
	if got := errorCode(t, rec); got != "sandbox_not_found" {
		t.Fatalf("error.code = %q, want sandbox_not_found", got)
	}
	if ids := h.repo.IDs(); len(ids) != 0 {
		t.Fatalf("repo holds %v after a fork of an unknown source, want none", ids)
	}
	if n := len(h.srv.Views.All()); n != 0 {
		t.Fatalf("view store holds %d records, want none", n)
	}
	if calls := h.rec.Calls(); len(calls) != 0 {
		t.Fatalf("fakes recorded %v; an unknown source must be refused before any side effect", calls)
	}
}

// TestForkResponseParsesAsSandboxAndSessionResponse: the SDK parses the body
// with SandboxAndSessionResponse and builds a DisposableSandbox from
// response.json.{sandbox, session, routes}.
func TestForkResponseParsesAsSandboxAndSessionResponse(t *testing.T) {
	h := newHarness(t)
	h.servedThenStopped(t, "src")

	rec := h.post(t, forkURL("src"), []byte(`{"name":"fork-1"}`))
	wantStatus(t, rec, http.StatusOK)
	var body daemon.SandboxAndSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("fork response %s is not a SandboxAndSessionResponse: %v", rec.Body.String(), err)
	}
	if body.Sandbox.Name != "fork-1" {
		t.Fatalf("sandbox.name = %q, want fork-1", body.Sandbox.Name)
	}
	if body.Sandbox.Status != wireRunning {
		t.Fatalf("sandbox.status = %q, want %q", body.Sandbox.Status, wireRunning)
	}
	if body.Session.ID == "" {
		t.Fatal("session.id is empty")
	}
	if body.Sandbox.CurrentSessionID != body.Session.ID {
		t.Fatalf("sandbox.currentSessionId = %q, want the session's %q", body.Sandbox.CurrentSessionID, body.Session.ID)
	}
	if body.Session.Status != wireRunning {
		t.Fatalf("session.status = %q, want %q", body.Session.Status, wireRunning)
	}
	if body.Routes == nil || len(body.Routes) != 1 || body.Routes[0].DHCPort != 3000 {
		t.Fatalf("routes = %v, want one inherited route for port 3000", body.Routes)
	}
	// The fork is addressable afterwards under its own name.
	got := getSandbox(t, h, "fork-1")
	if got.Sandbox.Name != "fork-1" || got.Sandbox.Status != wireRunning {
		t.Fatalf("GET fork = %+v, want a running sandbox named fork-1", got.Sandbox)
	}
}

// TestForkResponseRoutesKeyIsPresentAndEmpty: routes is a REQUIRED key in the
// SDK's validator, so the literal key must be in the bytes — a null or omitted
// value throws in the client even though a parsed slice would look empty.
func TestForkResponseRoutesKeyIsPresentAndEmpty(t *testing.T) {
	h := newHarness(t)
	body := `{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"src"}`
	rec := h.post(t, "/v3/sandboxes", []byte(body))
	wantStatus(t, rec, http.StatusOK)
	var created daemon.CreateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("create source: %v", err)
	}
	h.stopSession(t, created.Session.ID)

	rec = h.post(t, forkURL("src"), []byte(`{"name":"fork-1"}`))
	wantStatus(t, rec, http.StatusOK)
	raw := rec.Body.String()
	if !strings.Contains(raw, `"routes":[]`) {
		t.Fatalf("body %s does not contain the literal \"routes\":[]", raw)
	}
}

// TestForkCopiesSourceConfig: with no overrides the fork inherits the source's
// timeout, resources and environment variables.
func TestForkCopiesSourceConfig(t *testing.T) {
	h := newHarness(t)
	body := `{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"src","ports":[3000],"timeout":90000,"resources":{"vcpus":2},"env":{"FOO":"bar"}}`
	rec := h.post(t, "/v3/sandboxes", []byte(body))
	wantStatus(t, rec, http.StatusOK)
	var created daemon.CreateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("create source: %v", err)
	}
	h.stopSession(t, created.Session.ID)

	got := forkSandbox(t, h, "src", `{"name":"fork-1"}`)
	if got.Session.Timeout != 90000 {
		t.Fatalf("fork session.timeout = %d, want the copied 90000", got.Session.Timeout)
	}
	if got.Session.VCPUs != 2 || got.Session.Memory != 4096 {
		t.Fatalf("fork resources = %d/%d, want the copied 4096/2", got.Session.Memory, got.Session.VCPUs)
	}
	srcView, ok := h.srv.Views.Get("src")
	if !ok {
		t.Fatal("source view missing")
	}
	forkView, ok := h.srv.Views.Get("fork-1")
	if !ok {
		t.Fatal("fork view missing")
	}
	if forkView.Env["FOO"] != "bar" {
		t.Fatalf("fork env = %v, want the copied FOO=bar", forkView.Env)
	}
	if len(srcView.Env) != 1 || srcView.Env["FOO"] != "bar" {
		t.Fatalf("source env = %v, want the unchanged FOO=bar", srcView.Env)
	}
}

// TestForkHonoursNameTimeoutAndResources: name, timeout and resources are
// fields this daemon can honour, so each override must be applied and visible
// on a subsequent GET of the fork — while the source keeps its own values.
func TestForkHonoursNameTimeoutAndResources(t *testing.T) {
	h := newHarness(t)
	h.servedThenStopped(t, "src")

	body := `{"name":"fork-1","timeout":120000,"resources":{"vcpus":2,"memory":512}}`
	got := forkSandbox(t, h, "src", body)
	if got.Sandbox.Name != "fork-1" {
		t.Fatalf("fork sandbox.name = %q, want fork-1", got.Sandbox.Name)
	}
	if got.Session.Timeout != 120000 {
		t.Fatalf("fork session.timeout = %d, want the overridden 120000", got.Session.Timeout)
	}
	if got.Session.VCPUs != 2 || got.Session.Memory != 512 {
		t.Fatalf("fork resources = %d/%d, want the overridden 512/2", got.Session.Memory, got.Session.VCPUs)
	}

	after := getSandbox(t, h, "fork-1")
	if after.Sandbox.Name != "fork-1" || after.Session.Timeout != 120000 ||
		after.Session.VCPUs != 2 || after.Session.Memory != 512 {
		t.Fatalf("GET fork after fork = (%q, timeout %d, %d/%d), want (fork-1, 120000, 512/2)",
			after.Sandbox.Name, after.Session.Timeout, after.Session.Memory, after.Session.VCPUs)
	}
	src := getSandbox(t, h, "src")
	if src.Session.Timeout != 60000 || src.Session.VCPUs != 1 || src.Session.Memory != int64(sandbox.MinMemoryMiB) {
		t.Fatalf("source after fork = (timeout %d, %d/%d), want the unchanged (60000, %d/1)",
			src.Session.Timeout, src.Session.Memory, src.Session.VCPUs, sandbox.MinMemoryMiB)
	}
}

// TestForkRefusesUnsupportedFieldsByName: every fork field this daemon has no
// concept of is refused with 400 unsupported_parameter naming the parameter,
// before any side effect — never accepted and silently ignored.
func TestForkRefusesUnsupportedFieldsByName(t *testing.T) {
	cases := []struct {
		field string
		body  string
	}{
		{"persistent", `{"persistent":true}`},
		{"networkPolicy", `{"networkPolicy":{"mode":"deny-all"}}`},
		{"networkId", `{"networkId":"net_1"}`},
		{"tags", `{"tags":{"env":"staging"}}`},
		{"snapshotExpiration", `{"snapshotExpiration":1000}`},
		{"expiryNotificationLeadTime", `{"expiryNotificationLeadTime":1000}`},
		{"keepLastSnapshots", `{"keepLastSnapshots":{"count":2}}`},
		{"region", `{"region":"sfo1"}`},
		{"failoverRegions", `{"failoverRegions":["sfo1"]}`},
		{"mounts", `{"mounts":{"/data":{"drive":"d"}}}`},
	}
	for _, tc := range cases {
		t.Run(tc.field, func(t *testing.T) {
			h := newHarness(t)
			h.servedThenStopped(t, "src")
			h.rec.Reset()

			rec := h.post(t, forkURL("src"), []byte(tc.body))
			wantStatus(t, rec, http.StatusBadRequest)
			if got := errorCode(t, rec); got != "unsupported_parameter" {
				t.Fatalf("error.code = %q, want unsupported_parameter", got)
			}
			if msg := errorMessage(t, rec); !strings.Contains(msg, tc.field) {
				t.Fatalf("error.message = %q, want it to name %q", msg, tc.field)
			}
			if calls := h.rec.Calls(); len(calls) != 0 {
				t.Fatalf("fakes recorded %v; a refused fork must have no side effect", calls)
			}
			if ids := h.repo.IDs(); len(ids) != 1 || ids[0] != "src" {
				t.Fatalf("repo holds %v, want only the source src", ids)
			}
		})
	}
}

// TestForkAcceptsPersistentFalse: persistent:false agrees with the always-false
// value the wire reports, so it is accepted as a no-op rather than refused.
func TestForkAcceptsPersistentFalse(t *testing.T) {
	h := newHarness(t)
	h.servedThenStopped(t, "src")

	got := forkSandbox(t, h, "src", `{"name":"fork-1","persistent":false}`)
	if got.Sandbox.Name != "fork-1" || got.Sandbox.Persistent {
		t.Fatalf("fork = (%q, persistent=%v), want (fork-1, false)", got.Sandbox.Name, got.Sandbox.Persistent)
	}
}

// TestForkDuplicateDestinationIs409: a destination name already held is a
// visible conflict (sandbox_exists), not an adoption and not a silent overwrite.
func TestForkDuplicateDestinationIs409(t *testing.T) {
	h := newHarness(t)
	h.servedThenStopped(t, "src")
	h.create(t, "taken")

	rec := h.post(t, forkURL("src"), []byte(`{"name":"taken"}`))
	wantStatus(t, rec, http.StatusConflict)
	if got := errorCode(t, rec); got != "sandbox_exists" {
		t.Fatalf("error.code = %q, want sandbox_exists", got)
	}
	got := getSandbox(t, h, "taken")
	if got.Sandbox.Name != "taken" || got.Session.Status != wireRunning {
		t.Fatalf("existing sandbox after refused fork = (%q, %q), want the untouched running sandbox",
			got.Sandbox.Name, got.Session.Status)
	}
}
