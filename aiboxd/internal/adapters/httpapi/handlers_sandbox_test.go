package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"aiboxd/internal/domain"
)

// --- create ----------------------------------------------------------------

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
	if want := domain.SessionID(name, 1); body.Sandbox.CurrentSessionID != want || body.Session.ID != want {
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
	if body.Session.Region != defaultRegion {
		t.Errorf("session.region = %q, want %q", body.Session.Region, defaultRegion)
	}
	if body.Session.Timeout != 60000 {
		t.Errorf("session.timeout = %d, want the requested 60000", body.Session.Timeout)
	}
	if body.Session.Cwd != defaultCwd {
		t.Errorf("session.cwd = %q, want %q", body.Session.Cwd, defaultCwd)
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

// --- the id charset at the wire --------------------------------------------

// TestCreateRejectsAnUnderscoreInTheSandboxName is the defect the live run
// exposed, asserted on the wire.
//
// "alpine_3.20" was accepted by create, then failed at Boot because the
// firecracker jailer refuses '_' in its --id ("Invalid instance ID: Invalid
// char (_) at position 6"). The client got 500 internal_error after side
// effects had been created and compensated. It must be a 400 before anything is
// built.
//
// MUTATION that makes this red: put '_' back in the domain's alphabet (or in
// its mirror in the firecracker adapter). The status becomes 500 — with a stub
// runtime, the refused id surfaces as a boot error instead — and both the
// status and the no-side-effects assertions below fail.
func TestCreateRejectsAnUnderscoreInTheSandboxName(t *testing.T) {
	h := newHarness(t)
	rec := h.post(t, "/v3/sandboxes", createBody("alpine_3.20"))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (a jailer-refused id is the client's, not ours); body %s",
			rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != CodeBadRequest {
		t.Errorf("error.code = %q, want %q", got, CodeBadRequest)
	}
	// The client must learn the rule, not the internal constant.
	msg := errorMessage(t, rec)
	for _, want := range []string{"alpine_3.20", "A-Za-z0-9"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error.message = %q, want it to contain %q", msg, want)
		}
	}
	if strings.Contains(msg, "._-") {
		t.Errorf("error.message = %q still advertises '_' as an allowed character", msg)
	}

	// Nothing may be constructed for a request that cannot boot.
	if calls := h.rec.Calls(); len(calls) != 0 {
		t.Fatalf("side effects for a rejected name: %v; a validation failure must precede them", calls)
	}
	if ids := h.repo.IDs(); len(ids) != 0 {
		t.Fatalf("repo ids = %v, want none for a rejected create", ids)
	}
	// The body must not leak a host path or a jailer diagnostic.
	assertNoHostPathLeak(t, "create alpine_3.20", rec)
}

// TestCreateBadNameBodyIsTheErrorEnvelope pins the shape a client parses, so a
// later refactor cannot turn this 400 back into a 500 or move the message out
// of the nested envelope the SDK requires (api-client/base-client.js:103).
func TestCreateBadNameBodyIsTheErrorEnvelope(t *testing.T) {
	h := newHarness(t)
	rec := h.post(t, "/v3/sandboxes", createBody("alpine_3.20"))

	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("content-type = %q, want application/json", ct)
	}
	var body struct {
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %s is not JSON: %v", rec.Body.String(), err)
	}
	if body.Error == nil {
		t.Fatalf("body %s has no nested error object; the SDK reads error.message", rec.Body.String())
	}
	if body.Error.Code != CodeBadRequest {
		t.Errorf("error.code = %q, want %q", body.Error.Code, CodeBadRequest)
	}
	if body.Error.Message == "" {
		t.Error("error.message is empty; the SDK's validator requires a string and the client needs the reason")
	}
	assertNoHostPathLeak(t, "create alpine_3.20", rec)
}

// assertNoHostPathLeak rejects a body that names a host path or quotes the
// jailer's own diagnostic. The create path must refuse the name itself;
// anything that reached the runtime has already read files and run a process,
// and its error carries the jailer's exit text — the 500 this change prevents.
func assertNoHostPathLeak(t *testing.T, where string, rec *httptest.ResponseRecorder) {
	t.Helper()
	body := rec.Body.String()
	for _, leak := range []string{"/", "jailer", "Invalid instance ID", "exited with code"} {
		if strings.Contains(body, leak) {
			t.Errorf("%s: body leaks %q: %s", where, leak, body)
		}
	}
}

// TestCreateAcceptsEveryNameTheJailerAccepts is the positive half at the wire:
// narrowing the alphabet must not have narrowed it further than the jailer's.
func TestCreateAcceptsEveryNameTheJailerAccepts(t *testing.T) {
	for _, name := range []string{"sb-1", "alpine-3.20", "my.sandbox.v2", "ABCdef0123.-"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			rec := h.post(t, "/v3/sandboxes", createBody(name))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 for %q; body %s", rec.Code, name, rec.Body.String())
			}
			if ids := h.repo.IDs(); len(ids) != 1 || ids[0] != name {
				t.Errorf("repo ids = %v, want [%s]", ids, name)
			}
		})
	}
}

// TestCreateRejectsPersistentTrue: durability is a promise this backend cannot
// keep, so the call that asks for it fails rather than a later read.
func TestCreateRejectsPersistentTrue(t *testing.T) {
	h := newHarness(t)
	var req map[string]any
	if err := json.Unmarshal(createBody("p1"), &req); err != nil {
		t.Fatalf("unmarshal test body: %v", err)
	}
	req["persistent"] = true
	raw, _ := json.Marshal(req)

	rec := h.post(t, "/v3/sandboxes", raw)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != CodeUnsupportedParameter {
		t.Errorf("error.code = %q, want %q", got, CodeUnsupportedParameter)
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "persistent") {
		t.Errorf("error.message = %q, want it to name persistent", msg)
	}

	// Explicit false is the SDK's default and must be accepted.
	req["persistent"] = false
	raw, _ = json.Marshal(req)
	if rec := h.post(t, "/v3/sandboxes", raw); rec.Code != http.StatusOK {
		t.Errorf("persistent:false: status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
}

// TestCreateUsesClientNameWhenPresent: the SDK's `name` is the wire sandbox
// name, which is this backend's sandbox id (decision #1972).
func TestCreateUsesClientNameWhenPresent(t *testing.T) {
	h := newHarness(t)
	rec := h.post(t, "/v3/sandboxes", createBody("named"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var body CreateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Sandbox.Name != "named" {
		t.Errorf("sandbox.name = %q, want the client's name \"named\"", body.Sandbox.Name)
	}
	if ids := h.repo.IDs(); len(ids) != 1 || ids[0] != "named" {
		t.Errorf("repo ids = %v, want [named]; a client-supplied name must be used as the id", ids)
	}
}

// TestCreateGeneratesNameWhenAbsent: without a name the id generator mints one.
func TestCreateGeneratesNameWhenAbsent(t *testing.T) {
	h := newHarness(t)
	oc := reqBody{ProjectID: "prj_x", Image: "vercel/sandbox/universal:latest"}
	rec := h.post(t, "/v3/sandboxes", oc.raw(t))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var body CreateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body.Sandbox.Name == "" {
		t.Fatal("sandbox.name is empty; an absent name must be generated")
	}
	// The generated name is the fake's, which mints sb-1, sb-2, ...
	if body.Sandbox.Name != "sb-1" {
		t.Errorf("generated name = %q, want the id generator's first id sb-1", body.Sandbox.Name)
	}

	// Two name-less creates get distinct names and distinct session ids.
	second := h.post(t, "/v3/sandboxes", oc.raw(t))
	var b2 CreateSandboxResponse
	if err := json.Unmarshal(second.Body.Bytes(), &b2); err != nil {
		t.Fatalf("unmarshal second: %v", err)
	}
	if b2.Sandbox.Name == body.Sandbox.Name {
		t.Errorf("both creates produced name %q", b2.Sandbox.Name)
	}
	if b2.Session.ID == body.Session.ID {
		t.Errorf("both creates produced session id %q", b2.Session.ID)
	}
}

// TestCreateRequiresProjectIDAndImage: both are required by this backend.
func TestCreateRequiresProjectIDAndImage(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct {
		name string
		req  reqBody
		want string
	}{
		{"no projectId", reqBody{Image: "vercel/sandbox/universal:latest"}, "projectId"},
		{"no image", reqBody{ProjectID: "prj_x"}, "image"},
	} {
		rec := h.post(t, "/v3/sandboxes", tc.req.raw(t))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400; body %s", tc.name, rec.Code, rec.Body.String())
			continue
		}
		if got := errorCode(t, rec); got != CodeBadRequest {
			t.Errorf("%s: code = %q, want %q", tc.name, got, CodeBadRequest)
		}
		if msg := errorMessage(t, rec); !strings.Contains(msg, tc.want) {
			t.Errorf("%s: message %q does not name %s", tc.name, msg, tc.want)
		}
	}
}

// TestCreateMapsTheImage: the image the use case receives is the mapped
// reference, not the managed name.
func TestCreateMapsTheImage(t *testing.T) {
	h := newHarness(t)
	rec := h.post(t, "/v3/sandboxes", createBody("mapped"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	refs := h.artifacts.Materialized()
	if len(refs) != 1 {
		t.Fatalf("materialized %d images, want 1", len(refs))
	}
	if got := refs[0].String(); got != "alpine:3.20" {
		t.Errorf("materialized %q, want the mapped target alpine:3.20", got)
	}
}

// TestCreateSurfacesImageErrors: the S4 codes reach the client through the one
// error path, with 400.
func TestCreateSurfacesImageErrors(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct {
		image string
		code  string
	}{
		{"vercel/sandbox/nope", CodeUnknownImage},
		{"vercel/sandbox/arch", CodeUnsupportedImageArch},
		{"http://alpine:3.20", CodeInvalidImage},
		{"alpine", CodeInvalidImage},
	} {
		rec := h.post(t, "/v3/sandboxes", reqBody{ProjectID: "prj_x", Image: tc.image}.raw(t))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400; body %s", tc.image, rec.Code, rec.Body.String())
			continue
		}
		if got := errorCode(t, rec); got != tc.code {
			t.Errorf("%s: code = %q, want %q", tc.image, got, tc.code)
		}
	}
	if ids := h.repo.IDs(); len(ids) != 0 {
		t.Errorf("a failed create registered %v", ids)
	}
}

// --- get -------------------------------------------------------------------

// TestGetUnknownSandboxIs404: Sandbox.getOrCreate treats 404 as "create one",
// which is its designed behaviour (sandbox.js:557-564), so an unknown name must
// be exactly a 404 and nothing else.
func TestGetUnknownSandboxIs404(t *testing.T) {
	h := newHarness(t)
	rec := h.get(t, "/v2/sandboxes/ghost?teamId=t&projectId=prj_x")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body %s", rec.Code, rec.Body.String())
	}
	if got := errorCode(t, rec); got != CodeSandboxNotFound {
		t.Errorf("code = %q, want %q", got, CodeSandboxNotFound)
	}
	// The 404 must not be a control signal: no 410/422, no resume code.
	checkControlSignalScoped(t, "GET unknown", rec)
}

// TestGetStoppedSandboxIs200: Sandbox.get is NOT wrapped in withResume
// (sandbox.js:490-518 vs :649-660), so a stopped sandbox must still describe
// itself; see the rationale in handlers_sandbox.go.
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
	wantID := domain.SessionID("s", 2)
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
	if body.Session.Status != wireRunning || body.Sandbox.CurrentSessionID != domain.SessionID("live", 1) {
		t.Errorf("resume on running: status=%q currentSessionId=%q", body.Session.Status, body.Sandbox.CurrentSessionID)
	}
}

// --- list ------------------------------------------------------------------

// TestListFiltersByProjectQueryKey: the list takes `project`
// (api-client.js:621) while the single get takes `projectId`
// (api-client.js:609) — capture.jsonl:25 vs :23. The real API is inconsistent
// and this listener mimics it rather than tidying it.
func TestListFiltersByProjectQueryKey(t *testing.T) {
	h := newHarness(t)
	h.createIn(t, "a1", "prj_a")
	h.createIn(t, "a2", "prj_a")
	h.createIn(t, "b1", "prj_b")

	cases := []struct {
		query string
		want  []string
	}{
		{"?teamId=t&project=prj_a", []string{"a1", "a2"}},
		{"?teamId=t&project=prj_b", []string{"b1"}},
		{"?teamId=t&project=prj_none", nil},
		{"?teamId=t", []string{"a1", "a2", "b1"}},
	}
	for _, tc := range cases {
		rec := h.get(t, "/v2/sandboxes"+tc.query)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200; body %s", tc.query, rec.Code, rec.Body.String())
			continue
		}
		var body SandboxListResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: unmarshal: %v", tc.query, err)
		}
		var got []string
		for _, sb := range body.Sandboxes {
			got = append(got, sb.Name)
		}
		sort.Strings(got)
		if strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%s: names = %v, want %v", tc.query, got, tc.want)
		}
		if body.Pagination.Count != len(tc.want) {
			t.Errorf("%s: pagination.count = %d, want %d", tc.query, body.Pagination.Count, len(tc.want))
		}
		if body.Pagination.Next != nil {
			t.Errorf("%s: pagination.next = %v, want null", tc.query, *body.Pagination.Next)
		}
		if body.Sandboxes == nil {
			t.Errorf("%s: sandboxes is null; the SDK requires an array (validators.js:260-263)", tc.query)
		}
	}

	// The key the GET route uses must NOT filter the list: `projectId` is not
	// the list's key, and accepting both everywhere would hide the real API's
	// inconsistency from the client we are proving.
	rec := h.get(t, "/v2/sandboxes?projectId=prj_a")
	var body SandboxListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("projectId on list: unmarshal: %v", err)
	}
	if len(body.Sandboxes) != 3 {
		t.Errorf("projectId on list filtered to %d; the list key is `project` (api-client.js:621)", len(body.Sandboxes))
	}
}

// --- session id ------------------------------------------------------------

// TestSessionIDIsDerivedFromSandboxID: the FIRST boot's id is "sess_" +
// sandbox id, and a stop does not change it — the epoch moves on RESUME, not on
// stop, so a client that only stops sees the id it always saw.
func TestSessionIDIsDerivedFromSandboxID(t *testing.T) {
	for _, id := range []string{"my-sandbox", "sb-1", "a.b.c"} {
		if got, want := domain.SessionID(id, 1), "sess_"+id; got != want {
			t.Errorf("SessionID(%q, 1) = %q, want %q", id, got, want)
		}
	}
	// A stop leaves the epoch where it was: unlike the pre-resume contract,
	// stopped is NOT terminal (domain/sandbox.go:50-75), so what this pins now
	// is that STOP alone never mints a second id.
	h := newHarness(t)
	h.create(t, "terminal")
	h.stop(t, "sess_terminal")
	rec := h.get(t, "/v2/sandboxes/terminal")
	var body SandboxAndSessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if want := domain.SessionID("terminal", 1); body.Session.ID != want {
		t.Errorf("session id = %q after stop, want %q", body.Session.ID, want)
	}
}

// --- the scoped-control-signal rule ----------------------------------------

// The old "no route ever answers 410/422" invariant is
// replaced by TestResumeSignalsAreScoped in errors_test.go: resume exists, so
// 410/422 ARE emitted deliberately, and what still holds is that they carry the
// SDK's control-signal codes and nothing else. The walk there covers every
// registered route; the stop-route expectations it used to carry are asserted
// by handlers_stop_test.go.

// --- helpers ---------------------------------------------------------------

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

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	return errorBody(t, rec).Code
}

func errorMessage(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	return errorBody(t, rec).Message
}

func errorBody(t *testing.T, rec *httptest.ResponseRecorder) ErrorBody {
	t.Helper()
	var body APIError
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %s is not the error envelope: %v", rec.Body.String(), err)
	}
	return body.Err
}

// nowMillis is the timestamp source this adapter uses for every wire time,
// asserted here so a second source cannot appear in the handler.
func TestNowMillisIsMilliseconds(t *testing.T) {
	got := nowMillis()
	if want := time.Now().UnixMilli(); got < want-1000 || got > want+1000 {
		t.Errorf("nowMillis() = %d, want ≈%d (unix milliseconds)", got, want)
	}
}
