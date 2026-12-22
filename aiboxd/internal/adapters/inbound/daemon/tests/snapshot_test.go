package tests

import (
	"aiboxd/internal/adapters/inbound/daemon"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"

	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/adapters/outbound/fake"
)

// The snapshot HTTP surface.
//
// # The route shadowing hazard this file exists to pin
//
// The dispatcher walks the route table in order and takes the FIRST match
// (router.go:lookup). GET /v2/sandboxes/{name} is three segments and so is
// GET /v2/sandboxes/snapshots, which means the literal listing is answered by
// the name route — 404 sandbox_not_found — unless it is registered earlier.
// TestSnapshotRoutesNotShadowedByNameRoute is the guard.

// snapshotHarness is the wired harness with the snapshot service installed, as
// the composition root installs it, plus handles on the fake ports the snapshot
// path records into.
type snapshotHarness struct {
	*harness
	snapshots *snapshot.SnapshotService
	store     *fake.SnapshotStore
	clock     *snapshotClock
}

// snapshotClock is the injected time source shared by the snapshot service and
// its registry, so retention deadlines are crossed by advancing it instead of
// sleeping.
type snapshotClock struct {
	mu  sync.Mutex
	now time.Time
}

func newSnapshotClock() *snapshotClock {
	return &snapshotClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *snapshotClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *snapshotClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newSnapshotHarness(t *testing.T) *snapshotHarness {
	t.Helper()
	h := wiredHarness(t)
	clock := newSnapshotClock()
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
	registry := snapshot.NewSnapshotRegistry()
	registry.SetNow(clock.Now)
	deps := snapshot.Deps{
		Deps:      sbDeps,
		Snapshots: fake.NewSnapshotStore(h.rec),
		Registry:  registry,
		Now:       clock.Now,
	}
	store := deps.Snapshots.(*fake.SnapshotStore)
	// The service is built against THIS Deps (the harness's own create use
	// case has a different registry), so a snapshot taken through the route is
	// the snapshot a create-from-snapshot can name only if the create use case
	// shares the registry. Rebuild create against the same Deps to model the
	// binary's single wiring — through the slice constructor, which is what
	// joins the create-from-snapshot seam to this registry and this store.
	h.createUC = snapshot.NewCreateSandbox(deps)
	h.srv = daemon.NewSandboxServer(h.createUC, h.repo, h.imageMap, daemon.ServerOptions{AuthToken: testToken})
	h.srv.SetCommandRunner(h.runUC)
	h.srv.SetStopRunner(h.stopUC)
	h.srv.SetResumeRunner(h.resumeUC)
	h.srv.SetDNS([]string{"203.0.113.9"})
	svc := snapshot.NewSnapshotService(deps, h.repo)
	h.srv.SetSnapshots(svc)
	return &snapshotHarness{harness: h, snapshots: svc, store: store, clock: clock}
}

// snapshotSession POSTs the snapshot route for sessionID, optionally with a
// body.
func (h *snapshotHarness) snapshotSession(t *testing.T, sessionID string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	return h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/snapshot", body)
}

// mustSnapshot takes a snapshot of a freshly created sandbox and returns the
// response body and the sandbox name.
func (h *snapshotHarness) mustSnapshot(t *testing.T, name string) daemon.CreateSnapshotResponse {
	t.Helper()
	created := h.create(t, name)
	rec := h.snapshotSession(t, created.Session.ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("snapshot %q: status = %d; body %s", name, rec.Code, rec.Body.String())
	}
	var body daemon.CreateSnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("snapshot %q: unmarshal: %v", name, err)
	}
	return body
}

// TestSnapshotGetListDelete covers the three snapshot-scoped routes: a created
// snapshot is listable and gettable, a delete answers the record now marked
// deleted, and the same id is gone from the list afterwards.
func TestSnapshotGetListDelete(t *testing.T) {
	h := newSnapshotHarness(t)
	snap := h.mustSnapshot(t, "srcdel").Snapshot

	// GET one.
	rec := h.get(t, "/v2/sandboxes/snapshots/"+snap.ID)
	if rec.Code != http.StatusOK {
		t.Fatalf("get: status = %d; body %s", rec.Code, rec.Body.String())
	}
	var got daemon.SnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("get: unmarshal: %v", err)
	}
	if got.Snapshot.ID != snap.ID {
		t.Errorf("get id = %q, want %q", got.Snapshot.ID, snap.ID)
	}

	// LIST.
	rec = h.get(t, "/v2/sandboxes/snapshots")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: status = %d; body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"snapshots":[`) {
		t.Fatalf("list body %s does not carry a snapshots array (an omitted or null one fails the SDK)", rec.Body.String())
	}
	var list daemon.SnapshotsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("list: unmarshal: %v", err)
	}
	if len(list.Snapshots) != 1 || list.Snapshots[0].ID != snap.ID {
		t.Errorf("list = %+v, want exactly %q", list.Snapshots, snap.ID)
	}
	if list.Pagination.Count != 1 {
		t.Errorf("pagination.count = %d, want 1", list.Pagination.Count)
	}
	if list.Pagination.Next != nil {
		t.Errorf("pagination.next = %q, want null: this backend has no cursor", *list.Pagination.Next)
	}

	// DELETE.
	rec = h.do(t, http.MethodDelete, "/v2/sandboxes/snapshots/"+snap.ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete: status = %d; body %s", rec.Code, rec.Body.String())
	}
	var deleted daemon.SnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &deleted); err != nil {
		t.Fatalf("delete: unmarshal: %v", err)
	}
	if deleted.Snapshot.ID != snap.ID || deleted.Snapshot.Status != string(snapshot.SnapshotStatusDeleted) {
		t.Errorf("delete answered %+v, want id %q status %q", deleted.Snapshot, snap.ID, snapshot.SnapshotStatusDeleted)
	}
	if got := h.store.Deleted(); len(got) != 1 || got[0] != snap.ID {
		t.Errorf("store deletes = %v, want [%q]", got, snap.ID)
	}

	// The list is empty afterwards, and still an ARRAY.
	rec = h.get(t, "/v2/sandboxes/snapshots")
	if !strings.Contains(rec.Body.String(), `"snapshots":[]`) {
		t.Errorf("list after delete = %s, want an empty snapshots array (never null)", rec.Body.String())
	}
}

// TestSnapshotDeleteTwiceIs410: the second delete names a snapshot that is gone.
// Snapshot.delete is NOT wrapped in withResume, so 410 snapshot_not_found is an
// answer the client surfaces, not a retry signal.
func TestSnapshotDeleteTwiceIs410(t *testing.T) {
	h := newSnapshotHarness(t)
	snap := h.mustSnapshot(t, "twice").Snapshot

	if rec := h.do(t, http.MethodDelete, "/v2/sandboxes/snapshots/"+snap.ID, nil); rec.Code != http.StatusOK {
		t.Fatalf("first delete: status = %d; body %s", rec.Code, rec.Body.String())
	}
	rec := h.do(t, http.MethodDelete, "/v2/sandboxes/snapshots/"+snap.ID, nil)
	if rec.Code != http.StatusGone {
		t.Fatalf("second delete: status = %d, want 410; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != daemon.CodeSnapshotNotFound {
		t.Errorf("second delete: error.code = %q, want %q", code, daemon.CodeSnapshotNotFound)
	}

	// A GET of the deleted snapshot answers the same way.
	rec = h.get(t, "/v2/sandboxes/snapshots/"+snap.ID)
	if rec.Code != http.StatusGone || errorCode(t, rec) != daemon.CodeSnapshotNotFound {
		t.Errorf("get after delete: status = %d code = %q, want 410 %q",
			rec.Code, errorCode(t, rec), daemon.CodeSnapshotNotFound)
	}
}

// TestCreateFromSnapshot: a create naming source:{type:"snapshot",snapshotId}
// restores THAT snapshot, boots via Resume (not Provision — a restored rootfs
// already carries the guest state a provision would rebuild), and reports the
// source snapshot as its current one.
func TestCreateFromSnapshot(t *testing.T) {
	h := newSnapshotHarness(t)
	snap := h.mustSnapshot(t, "origin").Snapshot
	// Resume must be observable: the harness's agent is the package fake, which
	// records calls on the shared recorder.
	h.rec.Reset()

	body := []byte(`{"projectId":"prj_x","name":"restored","source":{"type":"snapshot","snapshotId":"` + snap.ID + `"}}`)
	rec := h.post(t, "/v3/sandboxes", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("create from snapshot: status = %d; body %s", rec.Code, rec.Body.String())
	}
	var got daemon.CreateSandboxResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Sandbox.Name != "restored" {
		t.Errorf("sandbox.name = %q, want restored", got.Sandbox.Name)
	}
	if got.Sandbox.CurrentSnapshotID != snap.ID {
		t.Errorf("sandbox.currentSnapshotId = %q, want %q (the SDK reads it at validators.js:219)",
			got.Sandbox.CurrentSnapshotID, snap.ID)
	}

	if restores := h.store.Restores(); len(restores) != 1 {
		t.Fatalf("snapshot restores = %v, want one", restores)
	} else if restores[0].SnapshotID != snap.ID || restores[0].SandboxID != "restored" {
		t.Errorf("restored %+v, want snapshot %q into sandbox %q", restores[0], snap.ID, "restored")
	}

	calls := h.rec.Calls()
	if !containsCall(calls, "agent.Resume") {
		t.Errorf("agent calls = %v, want agent.Resume: a create from a snapshot re-provisions the restored disk", calls)
	}
	if containsCall(calls, "agent.Provision") {
		t.Errorf("agent calls = %v: a create from a snapshot must not Provision a disk that already has a guest", calls)
	}
}

// TestCreateFromSnapshotWithImageIs400: image and source are mutually
// exclusive, and the refusal is the client's (400 bad_request), not a 500.
func TestCreateFromSnapshotWithImageIs400(t *testing.T) {
	h := newSnapshotHarness(t)
	snap := h.mustSnapshot(t, "both").Snapshot

	body := []byte(`{"projectId":"prj_x","name":"both","image":"vercel/sandbox/universal:latest",` +
		`"source":{"type":"snapshot","snapshotId":"` + snap.ID + `"}}`)
	rec := h.post(t, "/v3/sandboxes", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != daemon.CodeBadRequest {
		t.Errorf("error.code = %q, want %q", code, daemon.CodeBadRequest)
	}
	if restores := h.store.Restores(); len(restores) != 0 {
		t.Errorf("the refused create restored %v; nothing may be touched", restores)
	}

	// An unknown source type is refused the same way, before any restore.
	body = []byte(`{"projectId":"prj_x","name":"gitty","source":{"type":"git","snapshotId":"` + snap.ID + `"}}`)
	rec = h.post(t, "/v3/sandboxes", body)
	if rec.Code != http.StatusBadRequest || errorCode(t, rec) != daemon.CodeBadRequest {
		t.Errorf("source type git: status = %d code = %q, want 400 %q", rec.Code, errorCode(t, rec), daemon.CodeBadRequest)
	}
}

// TestCreateFromMissingSnapshotIs410: the source names no created snapshot, and
// the answer is 410 snapshot_not_found. This is the ONE sandbox-level route that
// emits it — the SDK's getOrCreate deletes and re-creates on that code, which is
// the intent here — and it is why TestSnapshotNotFound410NotOnWithResumeRoutes
// excludes create.
func TestCreateFromMissingSnapshotIs410(t *testing.T) {
	h := newSnapshotHarness(t)
	for _, id := range []string{"snap-ghost", "snap-deleted"} {
		if id == "snap-deleted" {
			snap := h.mustSnapshot(t, "gone").Snapshot
			if rec := h.do(t, http.MethodDelete, "/v2/sandboxes/snapshots/"+snap.ID, nil); rec.Code != http.StatusOK {
				t.Fatalf("delete fixture: status = %d", rec.Code)
			}
			id = snap.ID
		}
		body := []byte(`{"projectId":"prj_x","name":"from-` + id + `","source":{"type":"snapshot","snapshotId":"` + id + `"}}`)
		rec := h.post(t, "/v3/sandboxes", body)
		if rec.Code != http.StatusGone {
			t.Fatalf("%s: status = %d, want 410; body %s", id, rec.Code, rec.Body.String())
		}
		if code := errorCode(t, rec); code != daemon.CodeSnapshotNotFound {
			t.Errorf("%s: error.code = %q, want %q", id, code, daemon.CodeSnapshotNotFound)
		}
	}
}

// TestCreateDuplicateNameIs409: a create naming a sandbox that already exists is
// a conflict on the wire, so a client is not silently handed somebody else's
// sandbox.
func TestCreateDuplicateNameIs409(t *testing.T) {
	h := newSnapshotHarness(t)
	h.create(t, "dup")
	rec := h.post(t, "/v3/sandboxes", createBody("dup"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate create: status = %d, want 409; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != daemon.CodeSandboxExists {
		t.Errorf("duplicate create: error.code = %q, want %q", code, daemon.CodeSandboxExists)
	}
}

// TestSnapshotNotFound410NotOnWithResumeRoutes is the scoping invariant applied
// to the new surface: snapshot_not_found appears on the snapshot-scoped routes
// (and on create-from-snapshot, the SDK's getOrCreate delete-and-recreate path)
// and NOWHERE that withResume wraps. sandbox_stopped appears on the session
// routes and never on a snapshot route.
func TestSnapshotNotFound410NotOnWithResumeRoutes(t *testing.T) {
	h := newSnapshotHarness(t)
	// A stopped sandbox, so the session routes have the resume signal to emit.
	stopped := h.create(t, "stopped")
	h.stopSession(t, stopped.Session.ID)
	// A Ready one, for the snapshot route's own 410 (snapshotting a stopped
	// session is the resume signal, not snapshot_not_found).
	h.create(t, "ready")

	cases := []struct {
		name   string
		method string
		target string
		body   []byte
		status int
		code   string
	}{
		// Session routes: sandbox_stopped, never snapshot_not_found.
		{"cmd on stopped", http.MethodPost, "/v2/sandboxes/sessions/" + stopped.Session.ID + "/cmd",
			[]byte(`{"command":"true","args":[]}`), http.StatusGone, daemon.CodeSandboxStopped},
		{"stop stale epoch", http.MethodPost, "/v2/sandboxes/sessions/" + stopped.Session.ID + "_2/stop",
			nil, http.StatusGone, daemon.CodeSandboxStopped},
		// Snapshotting a session that already ended is the resume signal.
		{"snapshot on stopped", http.MethodPost, "/v2/sandboxes/sessions/" + stopped.Session.ID + "/snapshot",
			nil, http.StatusGone, daemon.CodeSandboxStopped},
		// Snapshot-scoped routes: snapshot_not_found, never sandbox_stopped.
		{"get missing snapshot", http.MethodGet, "/v2/sandboxes/snapshots/snap-ghost", nil,
			http.StatusGone, daemon.CodeSnapshotNotFound},
		{"delete missing snapshot", http.MethodDelete, "/v2/sandboxes/snapshots/snap-ghost", nil,
			http.StatusGone, daemon.CodeSnapshotNotFound},
		// The name route for a literal-looking name is the LIST, so it is 200;
		// a sandbox named "snapshots" is unreachable by GET, which is the
		// cost of the literal-before-{name} ordering and is recorded here.
		{"literal list", http.MethodGet, "/v2/sandboxes/snapshots", nil, http.StatusOK, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := h.do(t, tc.method, tc.target, tc.body)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.status, rec.Body.String())
			}
			if tc.code == "" {
				return
			}
			if code := errorCode(t, rec); code != tc.code {
				t.Errorf("error.code = %q, want %q", code, tc.code)
			}
			checkControlSignalScoped(t, tc.name, rec)
		})
	}

	// A plain GET of the snapshotstopped sandbox still reports it, and the
	// snapshot INFO on it: the plain read never consults the resume path.
	rec := h.get(t, "/v2/sandboxes/ready")
	if rec.Code != http.StatusOK {
		t.Fatalf("get ready: status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"currentSessionId"`) {
		t.Errorf("get ready body %s lacks currentSessionId", rec.Body.String())
	}
}

// TestSnapshotSessionUnknownSessionIs404 and the negative-expiration refusal:
// the route's own input checks, kept apart from the state table.
func TestSnapshotSessionInputRefusals(t *testing.T) {
	h := newSnapshotHarness(t)
	created := h.create(t, "inp")

	rec := h.post(t, "/v2/sandboxes/sessions/sess_ghost/snapshot", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown session: status = %d, want 404; body %s", rec.Code, rec.Body.String())
	}
	rec = h.snapshotSession(t, created.Session.ID, []byte(`{"expiration":-1}`))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("negative expiration: status = %d, want 400; body %s", rec.Code, rec.Body.String())
	}
	rec = h.snapshotSession(t, created.Session.ID, []byte(`{"nope":1}`))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("unknown field: status = %d, want 400; body %s", rec.Code, rec.Body.String())
	}

	// The VALID expiration is carried through to the record.
	rec = h.snapshotSession(t, created.Session.ID, []byte(`{"expiration":3600000}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("snapshot with expiration: status = %d; body %s", rec.Code, rec.Body.String())
	}
	var got daemon.CreateSnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.Snapshot.ExpiresAt == nil {
		t.Fatal("expiresAt is absent after a request that set one")
	}
	if want := got.Snapshot.CreatedAt + 3600000; *got.Snapshot.ExpiresAt != want {
		t.Errorf("expiresAt = %d, want createdAt+expiration = %d", *got.Snapshot.ExpiresAt, want)
	}
}

// TestSnapshotRoutesUnwiredAre501: a server with no snapshot service answers the
// four routes with a typed 501, never a 500 and never a panic — the same rule
// the stop route follows.
func TestSnapshotRoutesUnwiredAre501(t *testing.T) {
	h := newHarness(t)
	cases := []struct{ method, target string }{
		{http.MethodPost, "/v2/sandboxes/sessions/sess_a/snapshot"},
		{http.MethodGet, "/v2/sandboxes/snapshots"},
		{http.MethodGet, "/v2/sandboxes/snapshots/snap-1"},
		{http.MethodDelete, "/v2/sandboxes/snapshots/snap-1"},
	}
	for _, tc := range cases {
		rec := h.do(t, tc.method, tc.target, nil)
		if rec.Code != http.StatusNotImplemented {
			t.Errorf("%s %s: status = %d, want 501; body %s", tc.method, tc.target, rec.Code, rec.Body.String())
			continue
		}
		if code := errorCode(t, rec); code != daemon.CodeNotImplemented {
			t.Errorf("%s %s: code = %q, want %q", tc.method, tc.target, code, daemon.CodeNotImplemented)
		}
	}
}

// TestSnapshotSessionRefusalsFollowTheStateTable: the session route's own state
// table, asserted through HTTP rather than the use case's unit tests.
func TestSnapshotSessionRefusalsFollowTheStateTable(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(t *testing.T, h *snapshotHarness) string
		status  int
		code    string
	}{
		{
			name: "stopping",
			arrange: func(t *testing.T, h *snapshotHarness) string {
				sb := parkedSandbox(t, h.harness, "halting", sandbox.StateStopping)
				return sb.CurrentSessionID()
			},
			status: http.StatusUnprocessableEntity, code: daemon.CodeSandboxStopping,
		},
		{
			name: "snapshotting",
			arrange: func(t *testing.T, h *snapshotHarness) string {
				sb := parkedSandbox(t, h.harness, "capturing", sandbox.StateSnapshotting)
				return sb.CurrentSessionID()
			},
			status: http.StatusUnprocessableEntity, code: daemon.CodeSandboxSnapshotting,
		},
		{
			name: "failed",
			arrange: func(t *testing.T, h *snapshotHarness) string {
				sb := parkedSandbox(t, h.harness, "dead", sandbox.StateFailed)
				return sb.CurrentSessionID()
			},
			status: http.StatusConflict, code: daemon.CodeSandboxNotResumable,
		},
		{
			name: "booting",
			arrange: func(t *testing.T, h *snapshotHarness) string {
				sb := parkedSandbox(t, h.harness, "starting", sandbox.StateBooting)
				return sb.CurrentSessionID()
			},
			status: http.StatusConflict, code: daemon.CodeSandboxNotReady,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newSnapshotHarness(t)
			sess := tc.arrange(t, h)
			rec := h.snapshotSession(t, sess, nil)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d; body %s", rec.Code, tc.status, rec.Body.String())
			}
			if code := errorCode(t, rec); code != tc.code {
				t.Errorf("error.code = %q, want %q", code, tc.code)
			}
			checkControlSignalScoped(t, tc.name, rec)
			if got := h.store.Created(); len(got) != 0 {
				t.Errorf("the refused snapshot captured %v", got)
			}
		})
	}
}

// containsCall reports whether line is in calls.
func containsCall(calls []string, line string) bool {
	for _, c := range calls {
		if c == line {
			return true
		}
	}
	return false
}
