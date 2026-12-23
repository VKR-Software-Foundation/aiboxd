package tests

import (
	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/inbound/daemon/httpx"

	"aiboxd/internal/domain/command"
	commandstore "aiboxd/internal/domain/command/store"
	"aiboxd/internal/domain/sandbox"
	sandboxstore "aiboxd/internal/domain/sandbox/store"
	"aiboxd/internal/domain/session"

	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/adapters/outbound/fake"
)

// The wire status literals the assertions read. They are the strings the SDK
// accepts (validators.js:84-92), spelled once so a test cannot pass on a typo.
const (
	wireRunning = "running"
	wireStopped = "stopped"
	wireFailed  = "failed"
)

// harness is one server wired against the in-memory fakes: a real
// sandbox.CreateSandbox, a real repo and a real view store, so the HTTP assertions
// exercise the same paths the binary does rather than a handler in isolation.
//
// fake is imported here, and only from a test. It is the module's own
// implementation of the ports; the production package must never import it,
// which TestDaemonImportsOnlyItsAllowedSlices still enforces over non-test files.
type harness struct {
	srv       *daemon.Server
	createUC  *sandbox.CreateSandbox
	stopUC    *sandbox.StopSandbox
	deleteUC  *sandbox.DeleteSandbox
	resumeUC  *sandbox.ResumeSandbox
	forkUC    *sandbox.ForkSandbox
	runUC     *command.RunCommand
	repo      *sandbox.Repo
	sessions  *session.Catalogue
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
	// wires daemon.SetFileSystem resolves the same machine the binary would.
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
	imageMap daemon.ImageMapSource
	// commands is the server's command registry, created once with the stdin
	// contention observer so a rebuilt server keeps the same wiring.
	commands *command.CommandRegistry
	// stdinContended receives when a stdin request contends on a command's
	// per-command operation lock.
	stdinContended chan struct{}
	// waitMu guards waitFn, the test-side callback the lock table's observer
	// dispatches to.
	waitMu sync.Mutex
	waitFn func(string)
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
	var h *harness
	locks := sandboxstore.NewLocks(sandboxstore.WithWaitObserver(func(id string) {
		h.signalWait(id)
	}))
	sbDeps := sandbox.Deps{
		Runtime:    fake.NewRuntime(rec),
		Network:    netAdapter,
		GuestAgent: control,
		Artifacts:  fake.NewArtifactStore(rec),
		IDs:        fake.NewIDs(),
		Machines:   sandbox.NewMachines(),
		Locks:      locks,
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
	stdinContended := make(chan struct{}, 1)
	commands := commandstore.NewCommandRegistry(commandstore.WithStdinOpWait(func() {
		select {
		case stdinContended <- struct{}{}:
		default:
		}
	}))
	h = &harness{
		createUC:       sandbox.NewCreateSandbox(sbDeps),
		stopUC:         sandbox.NewStopSandbox(sbDeps, repo),
		deleteUC:       sandbox.NewDeleteSandbox(sbDeps, repo),
		resumeUC:       sandbox.NewResumeSandbox(sbDeps, repo),
		forkUC:         sandbox.NewForkSandbox(sbDeps, repo),
		runUC:          command.NewRunCommand(deps, repo),
		repo:           repo,
		sessions:       session.NewCatalogue(),
		rec:            rec,
		artifacts:      sbDeps.Artifacts.(*fake.ArtifactStore),
		runtime:        sbDeps.Runtime.(*fake.Runtime),
		stream:         deps.Stream.(*fake.Streamer),
		net:            netAdapter,
		agent:          deps.Control.(*fake.Agent),
		machines:       sbDeps.Machines.(*sandbox.Machines),
		locks:          sbDeps.Locks.(*sandbox.Locks),
		commands:       commands,
		stdinContended: stdinContended,
		auth:           true,
	}
	imageMap, err := daemon.LoadImageMap("")
	if err != nil {
		t.Fatalf("LoadImageMap: %v", err)
	}
	h.imageMap = imageMap
	h.srv = h.newServer()
	// The catalogue is attached once to the repo; its view function reads the
	// current server's view store, so a rebuilt server (capSandboxes) still
	// resolves the views that server rendered from.
	h.sessions.Attach(repo, func(id string) session.ViewData {
		v, ok := h.srv.Views.Get(id)
		if !ok {
			now := time.Now().UnixMilli()
			return session.ViewData{
				Region:      "iad1",
				Timeout:     60000,
				Cwd:         "/vercel/sandbox",
				RequestedAt: now,
				CreatedAt:   now,
				UpdatedAt:   now,
			}
		}
		return session.ViewData{
			Region:           v.Region,
			Timeout:          v.Timeout,
			Cwd:              v.Cwd,
			RequestedAt:      v.RequestedAt,
			CreatedAt:        v.CreatedAt,
			UpdatedAt:        v.UpdatedAt,
			ProjectID:        v.ProjectID,
			SourceSnapshotID: v.SourceSnapshotID,
		}
	})
	return h
}

func (h *harness) newServer() *daemon.Server {
	srv := daemon.NewSandboxServerWithCommandRegistry(h.createUC, h.repo, h.imageMap, daemon.ServerOptions{AuthToken: testToken}, h.commands)
	srv.SetCommandRunner(h.runUC)
	srv.SetStopRunner(h.stopUC)
	srv.SetDeleteRunner(h.deleteUC)
	srv.SetResumeRunner(h.resumeUC)
	srv.SetForkRunner(h.forkUC)
	srv.SetSessions(h.sessions)
	// The resolved guest resolvers, as the composition root installs them. The
	// use case REFUSES a create with none (a guest that cannot resolve boots
	// Ready and then fails every name lookup), so a harness without this could
	// not create a sandbox at all. The value is a documentation address: the
	// fakes only record it.
	srv.SetDNS([]string{"203.0.113.9"})
	return srv
}

func (h *harness) signalWait(id string) {
	h.waitMu.Lock()
	fn := h.waitFn
	h.waitMu.Unlock()
	if fn != nil {
		fn(id)
	}
}

func (h *harness) onWait(fn func(string)) {
	h.waitMu.Lock()
	h.waitFn = fn
	h.waitMu.Unlock()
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
	h.srv = h.newServer()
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
func (h *harness) create(t *testing.T, name string) daemon.CreateSandboxResponse {
	t.Helper()
	return h.createIn(t, name, "prj_x")
}

func (h *harness) createIn(t *testing.T, name, project string) daemon.CreateSandboxResponse {
	t.Helper()
	req := reqBody{ProjectID: project, Image: "vercel/sandbox/universal:latest", Name: name, Ports: []int{3000}}
	rec := h.post(t, "/v3/sandboxes", req.raw(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("create %q: status = %d; body %s", name, rec.Code, rec.Body.String())
	}
	var body daemon.CreateSandboxResponse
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

// wantStatus fails with the body attached: a 401 assertion whose failure shows
// only "got 200" hides whether a handler ran.
func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body %s", rec.Code, want, rec.Body.String())
	}
}

// bindTestCommand puts a record in the registry, bound to the guest keys, and
// returns it. No command is actually started: what is under test is the route,
// and a running exec is what the binding describes.
func bindTestCommand(t *testing.T, h *harness, sandboxID, commandID, execID string) *command.CommandRecord {
	t.Helper()
	dto := daemon.CommandDTO{ID: commandID, SessionID: "sess_" + sandboxID}
	rec := h.srv.Commands.Put(sandboxID, command.Meta{ID: commandID})
	h.srv.Records.Put(rec, dto)
	if err := h.srv.Commands.BindStdin(rec, execID); err != nil {
		t.Fatalf("BindStdin: %v", err)
	}
	return rec
}

// bindLiveCommand records a command on the `live` sandbox bound to execID. The
// sandbox id is the one the route computes from sess_live, not a literal: the
// registry key must be the same on both sides or every test would 404.
func bindLiveCommand(t *testing.T, h *harness, execID string) *command.CommandRecord {
	t.Helper()
	return bindTestCommand(t, h, "live", "cmd_1", execID)
}

// onlyCommandID returns the single command id the registry holds, or "" if there
// is none or more than one. The command tests start exactly one command per
// sandbox, so "the only one" is unambiguous and needs no bookkeeping.
func (h *harness) onlyCommandID() string {
	ids := h.srv.Records.IDs()
	if len(ids) != 1 {
		return ""
	}
	return ids[0]
}

// execIDOf is the test-side lookup for "which guest exec is this command's stdin
// bound to": the binding is the registry's, reached through the record the
// handler stored, and no route exposes it.
func (h *harness) execIDOf(commandID string) string {
	for _, id := range h.srv.Records.IDs() {
		if id != commandID {
			continue
		}
		rec := h.srv.Records.RecordFor(id)
		if rec == nil {
			return ""
		}
		return rec.StdinExecID()
	}
	return ""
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

// bodyFor is the request body a route needs to get past its own decoding, so a
// 401 is not confused with a 400. An empty body is correct for every route that
// takes none (the stop route sends content-length 0, capture.jsonl:21).
func bodyFor(method, pattern string) []byte {
	if method != http.MethodPost {
		return nil
	}
	switch pattern {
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
	if n := len(h.srv.Views.All()); n != 0 {
		t.Errorf("%s: the view store holds %d records; a refused request must not write one", where, n)
	}
	if n := len(h.runtime.Specs()); n != 0 {
		t.Errorf("%s: the runtime booted %d machines; a refused request must not boot one", where, n)
	}
	if n := len(h.artifacts.Materialized()); n != 0 {
		t.Errorf("%s: the artifact store materialized %d images", where, n)
	}
}

// routeRequest issues the request that exercises a route: the pattern with a
// well-formed stand-in for each parameter, and a body for the methods that take
// one. Without a body a POST route fails at decode ("unexpected end of JSON
// input"), which is an error too — but not the one the route's own logic
// produces, so it would prove less.
func routeRequest(t *testing.T, srv *daemon.Server, method, pattern string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	var req *http.Request
	target := fillParams(pattern)
	if method == http.MethodPost {
		req = httptest.NewRequest(method, target, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	authed(req)
	srv.ServeHTTP(rec, req)
	return rec
}

func renderDisagreement(t *testing.T, method, pattern string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	httpx.WriteError(rec, &httpx.DisagreementError{Pattern: pattern, Registered: method, Request: http.MethodPatch})
	return rec
}
