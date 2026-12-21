package daemon

// The allowed export_*_test.go white-box suite at the daemon slice root.
//
// Almost every assertion about this adapter is made from the wire, in
// internal/adapters/inbound/daemon/tests — the request goes in, the response comes out, and no
// unexported identifier is involved. These files are the one permitted exception:
// the tests cannot be absorbed into the wire suite in ./tests because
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
// The white-box suite is split across behaviour-named export_*_test.go files at
// this slice root (this file holds the shared harness). It is not one file per
// source file — that layout is what the restructure removed.
// internal/adapters/inbound/daemon/tests/imports_test.go and
// internal/tools/layout/tests allow export_test.go / export_*_test.go only at a
// slice root and bound the count so the suite cannot grow back into a monolith.
//
// # The harness
//
// The white-box tests need the same wired server the black-box ones use, so the
// harness is reproduced here in package daemon (Go cannot share a _test.go
// symbol across packages). It wires the identical fakes and the identical
// server options; the only difference is that this copy can reach the fields
// the tests in this package assert on.

import (
	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
// is how a test reaches "the sandbox exists and then it failed" case without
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

func (h *harness) wireExec(a *wireAgent) *wireAgent {
	h.srv.SetFileSystem(a, h.machines)
	return a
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

// cmdPath is the command collection for a session.
func cmdPath(sessionID string) string {
	return "/v2/sandboxes/sessions/" + sessionID + "/cmd"
}

// waitingCommandBody is the waiting form the SDK sends (capture.jsonl:3:
// wait and logs both true, no cwd). Shared with the black-box command tests.
const waitingCommandBody = `{"command":"echo","args":["hello"],"env":{},"sudo":false,"wait":true,"logs":true}`

const detachedCommandBody = `{"command":"sleep","args":["1"],"env":{},"sudo":false}`
