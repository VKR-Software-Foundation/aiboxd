package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"aiboxd/internal/adapters/fake"
	"aiboxd/internal/app"
	"aiboxd/internal/domain"
)

// harness is one server wired against the in-memory fakes: a real
// app.CreateSandbox, a real repo and a real view store, so the HTTP assertions
// exercise the same paths the binary does rather than a handler in isolation.
//
// fake is imported here, and only from a test. It is the module's own
// implementation of the ports; the production package must never import it,
// which TestHTTPAPIImportsNoAdapter still enforces over non-test files.
type harness struct {
	srv       *Server
	createUC  *app.CreateSandbox
	stopUC    *app.StopSandbox
	resumeUC  *app.ResumeSandbox
	runUC     *app.RunCommand
	repo      *app.Repo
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
	machines *app.Machines
	// locks is the per-sandbox lock table the use cases were wired with, so a
	// rebuilt use case (capSandboxes) shares it instead of serializing on a
	// private one.
	locks *app.Locks
	// auth is whether do() attaches the credential. It is true when the
	// harness is built, so a test about something else does not repeat a header
	// on every request; a test about the gate turns it off with SetAuth.
	auth bool
	// imageMap is what the server was built with, so capSandboxes can rebuild the
	// server without reading the server's unexported field.
	imageMap ImageMapSource
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	rec := fake.NewRecorder()
	repo := app.NewRepo()
	netAdapter := fake.NewNetwork(rec)
	deps := app.Deps{
		Runtime:   fake.NewRuntime(rec),
		Network:   netAdapter,
		Agent:     fake.NewAgent(rec),
		Artifacts: fake.NewArtifactStore(rec),
		IDs:       fake.NewIDs(),
		Stream:    fake.NewStreamer(rec),
		Machines:  app.NewMachines(),
		Locks:     app.NewLocks(),
		// The explicit-snapshot port and its registry are wired like the other
		// ports: Deps.validate refuses nil, and a test that rebuilt the deps
		// without them would not construct a use case at all.
		Snapshots: fake.NewSnapshotStore(rec),
		Registry:  app.NewSnapshotRegistry(),
		// The repo IS the counter, so the admission rule reads the same
		// collection the list route serves. Capacity is left unconfigured here;
		// capSandboxes sets it on a rebuilt use case.
		Sandboxes: repo,
	}
	h := &harness{
		createUC:  app.NewCreateSandbox(deps),
		stopUC:    app.NewStopSandbox(deps, repo),
		resumeUC:  app.NewResumeSandbox(deps, repo),
		runUC:     app.NewRunCommand(deps, repo),
		repo:      repo,
		rec:       rec,
		artifacts: deps.Artifacts.(*fake.ArtifactStore),
		runtime:   deps.Runtime.(*fake.Runtime),
		stream:    deps.Stream.(*fake.Streamer),
		net:       netAdapter,
		agent:     deps.Agent.(*fake.Agent),
		machines:  deps.Machines,
		locks:     deps.Locks,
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
// the capacity impossible to change under a running daemon.
func (h *harness) capSandboxes(t *testing.T, n int) {
	t.Helper()
	max, err := domain.NewMaxSandboxes(n)
	if err != nil {
		t.Fatalf("NewMaxSandboxes(%d): %v", n, err)
	}
	deps := app.Deps{
		Runtime:   h.runtime,
		Network:   fake.NewNetwork(h.rec),
		Agent:     h.agent,
		Artifacts: h.artifacts,
		IDs:       fake.NewIDs(),
		Stream:    h.stream,
		Machines:  h.machines,
		Locks:     h.locks,
		Snapshots: fake.NewSnapshotStore(h.rec),
		Registry:  app.NewSnapshotRegistry(),
		Sandboxes: h.repo,
		Capacity:  max,
	}
	h.createUC = app.NewCreateSandbox(deps)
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
func (h *harness) runtimeStops() []domain.MachineRef {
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
	sandboxID, _, ok := domain.ParseSessionID(sessionID)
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

// onlyCommandID returns the single command id the registry holds, or "" if there
// is none or more than one. The command tests start exactly one command per
// sandbox, so "the only one" is unambiguous and needs no bookkeeping.
func (h *harness) onlyCommandID() string {
	h.srv.commands.mu.Lock()
	defer h.srv.commands.mu.Unlock()
	if len(h.srv.commands.m) != 1 {
		return ""
	}
	for k := range h.srv.commands.m {
		return k.commandID
	}
	return ""
}
