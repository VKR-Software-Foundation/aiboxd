package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aiboxd/internal/adapters/fake"
	"aiboxd/internal/app"
	"aiboxd/internal/domain"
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
	snapshots *app.SnapshotService
	store     *fake.SnapshotStore
}

func newSnapshotHarness(t *testing.T) *snapshotHarness {
	t.Helper()
	h := wiredHarness(t)
	// One Deps value is shared by every use case, so the store the service
	// writes into is the store the harness's Deps already holds.
	deps := app.Deps{
		Runtime:   h.runtime,
		Network:   h.net,
		Agent:     h.agent,
		Artifacts: h.artifacts,
		IDs:       fake.NewIDs(),
		Stream:    h.stream,
		Machines:  h.machines,
		Locks:     h.locks,
		Snapshots: fake.NewSnapshotStore(h.rec),
		Registry:  app.NewSnapshotRegistry(),
		Sandboxes: h.repo,
	}
	store := deps.Snapshots.(*fake.SnapshotStore)
	// The service is built against THIS Deps (the harness's own create use
	// case has a different registry), so a snapshot taken through the route is
	// the snapshot a create-from-snapshot can name only if the create use case
	// shares the registry. Rebuild create against the same Deps to model the
	// binary's single wiring.
	h.createUC = app.NewCreateSandbox(deps)
	h.srv = NewSandboxServer(h.createUC, h.repo, h.imageMap, ServerOptions{AuthToken: testToken})
	h.srv.SetCommandRunner(h.runUC)
	h.srv.SetStopRunner(h.stopUC)
	h.srv.SetResumeRunner(h.resumeUC)
	h.srv.SetDNS([]string{"203.0.113.9"})
	svc := app.NewSnapshotService(deps, h.repo)
	h.srv.SetSnapshots(svc)
	return &snapshotHarness{harness: h, snapshots: svc, store: store}
}

// snapshotSession POSTs the snapshot route for sessionID, optionally with a
// body.
func (h *snapshotHarness) snapshotSession(t *testing.T, sessionID string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	return h.post(t, "/v2/sandboxes/sessions/"+sessionID+"/snapshot", body)
}

// mustSnapshot takes a snapshot of a freshly created sandbox and returns the
// response body and the sandbox name.
func (h *snapshotHarness) mustSnapshot(t *testing.T, name string) CreateSnapshotResponse {
	t.Helper()
	created := h.create(t, name)
	rec := h.snapshotSession(t, created.Session.ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("snapshot %q: status = %d; body %s", name, rec.Code, rec.Body.String())
	}
	var body CreateSnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("snapshot %q: unmarshal: %v", name, err)
	}
	return body
}

// TestSnapshotRoutesNotShadowedByNameRoute walks the table the way the
// dispatcher does and asserts that each snapshot route resolves to ITSELF, not
// to a {param} route registered above it.
//
// MUTATION: move the four snapshot rows below GET /v2/sandboxes/{name} → the
// list and the get resolve to the name route (or to the snapshot get with
// snapshotID "snapshots"), and every row here is red.
func TestSnapshotRoutesNotShadowedByNameRoute(t *testing.T) {
	cases := []struct {
		method  string
		target  string
		pattern string
		params  map[string]string
	}{
		{http.MethodPost, "/v2/sandboxes/sessions/sess_a/snapshot",
			"/v2/sandboxes/sessions/{sessionID}/snapshot", map[string]string{"sessionID": "sess_a"}},
		{http.MethodGet, "/v2/sandboxes/snapshots",
			"/v2/sandboxes/snapshots", nil},
		{http.MethodGet, "/v2/sandboxes/snapshots/snap-1",
			"/v2/sandboxes/snapshots/{snapshotID}", map[string]string{"snapshotID": "snap-1"}},
		{http.MethodDelete, "/v2/sandboxes/snapshots/snap-1",
			"/v2/sandboxes/snapshots/{snapshotID}", map[string]string{"snapshotID": "snap-1"}},
	}
	h := newHarness(t)
	for _, tc := range cases {
		p, rt, err := h.srv.lookup(httptest.NewRequest(tc.method, tc.target, nil))
		if err != nil {
			t.Errorf("%s %s: lookup: %v", tc.method, tc.target, err)
			continue
		}
		if rt.pattern != tc.pattern || rt.method != tc.method {
			t.Errorf("%s %s resolved to %s %s, want %s", tc.method, tc.target, rt.method, rt.pattern, tc.pattern)
			continue
		}
		for k, want := range tc.params {
			if p[k] != want {
				t.Errorf("%s %s: param %q = %q, want %q", tc.method, tc.target, k, p[k], want)
			}
		}
	}

	// And the name route still serves names that merely LOOK like the literal
	// routes, with the method the literal route does not own: a GET of a
	// sandbox named "snapshots" is the LIST, by contract, precisely because the
	// list is registered first — that is the trade this ordering makes.
	if _, rt, err := h.srv.lookup(httptest.NewRequest(http.MethodPost, "/v2/sandboxes/snapshots", nil)); err == nil {
		t.Errorf("POST /v2/sandboxes/snapshots resolved to %s %s; there is no such route", rt.method, rt.pattern)
	}
}

// TestSnapshotSessionReturnsSnapshotAndStoppedSession pins the create response:
// the snapshot record, and the SAME sandbox rendered as a stopped session that
// says it stopped because it was snapshot (stopReason "snapshot") and when the
// capture was taken.
//
// The SDK's session.snapshot (session.js:569-582) replaces the caller's session
// with response.json.session, so this body IS the client's new session; a
// status left at "running" would claim a guest exists after the VM was killed.
func TestSnapshotSessionReturnsSnapshotAndStoppedSession(t *testing.T) {
	h := newSnapshotHarness(t)
	created := h.create(t, "shotsrc")

	rec := h.snapshotSession(t, created.Session.ID, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	var body CreateSnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	snap := body.Snapshot
	if snap.ID == "" {
		t.Fatal("snapshot.id is empty")
	}
	if snap.Status != string(app.SnapshotStatusCreated) {
		t.Errorf("snapshot.status = %q, want %q", snap.Status, app.SnapshotStatusCreated)
	}
	if snap.SourceSessionID != created.Session.ID {
		t.Errorf("snapshot.sourceSessionId = %q, want %q", snap.SourceSessionID, created.Session.ID)
	}
	if snap.Region != defaultRegion {
		t.Errorf("snapshot.region = %q, want %q", snap.Region, defaultRegion)
	}
	if snap.SizeBytes <= 0 {
		t.Errorf("snapshot.sizeBytes = %d, want the store's size", snap.SizeBytes)
	}
	if snap.CreatedAt == 0 || snap.UpdatedAt == 0 {
		t.Errorf("snapshot timestamps are zero: created=%d updated=%d", snap.CreatedAt, snap.UpdatedAt)
	}

	if got := body.Session.Status; got != wireStopped {
		t.Errorf("session.status = %q, want %q", got, wireStopped)
	}
	if got := body.Session.StopReason; got != domain.StopReasonSnapshot {
		t.Errorf("session.stopReason = %q, want %q", got, domain.StopReasonSnapshot)
	}
	if body.Session.SnapshottedAt == nil {
		t.Error("session.snapshottedAt is absent; the SDK reads it as a number of ms")
	} else if *body.Session.SnapshottedAt != snap.CreatedAt {
		t.Errorf("session.snapshottedAt = %d, want the capture time %d", *body.Session.SnapshottedAt, snap.CreatedAt)
	}
	if body.Session.StoppedAt == nil {
		t.Error("session.stoppedAt is absent for a session the snapshot stopped")
	}

	// The fake RUNTIME was asked to stop the machine: a snapshot that only wrote
	// a record would be reporting a capture of a filesystem still being written.
	if stops := h.runtimeStops(); len(stops) != 1 {
		t.Errorf("runtime stops = %d, want 1", len(stops))
	}
	if created := h.store.Created(); len(created) != 1 {
		t.Fatalf("snapshot store creates = %d, want 1", len(created))
	} else if created[0].SnapshotID != snap.ID || created[0].SandboxID != "shotsrc" {
		t.Errorf("store created %+v, want snapshot %q of sandbox %q", created[0], snap.ID, "shotsrc")
	}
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
	var got SnapshotResponse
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
	var list SnapshotsResponse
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
	var deleted SnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &deleted); err != nil {
		t.Fatalf("delete: unmarshal: %v", err)
	}
	if deleted.Snapshot.ID != snap.ID || deleted.Snapshot.Status != string(app.SnapshotStatusDeleted) {
		t.Errorf("delete answered %+v, want id %q status %q", deleted.Snapshot, snap.ID, app.SnapshotStatusDeleted)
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
	if code := errorCode(t, rec); code != CodeSnapshotNotFound {
		t.Errorf("second delete: error.code = %q, want %q", code, CodeSnapshotNotFound)
	}

	// A GET of the deleted snapshot answers the same way.
	rec = h.get(t, "/v2/sandboxes/snapshots/"+snap.ID)
	if rec.Code != http.StatusGone || errorCode(t, rec) != CodeSnapshotNotFound {
		t.Errorf("get after delete: status = %d code = %q, want 410 %q",
			rec.Code, errorCode(t, rec), CodeSnapshotNotFound)
	}
}

// TestSnapshotDTOCarriesEveryZodField asserts the snapshot DTO emits every key
// validators.js:118-135 REQUIRES, in declaration order, with optional fields
// omitted while unset.
func TestSnapshotDTOCarriesEveryZodField(t *testing.T) {
	required := []string{"id", "sourceSessionId", "region", "status",
		"sizeBytes", "createdAt", "updatedAt"}

	dto := SnapshotDTO{
		ID:              "snap-1",
		SourceSessionID: "sess_a",
		Region:          "iad1",
		Status:          string(app.SnapshotStatusCreated),
		SizeBytes:       4096,
		CreatedAt:       1700000000000,
		UpdatedAt:       1700000000000,
	}
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, k := range required {
		if _, ok := m[k]; !ok {
			t.Errorf("snapshot DTO is missing required key %q (body %s)", k, raw)
		}
	}
	// Optional and unset: omitted, so the golden fixtures do not churn.
	for _, k := range []string{"regions", "expiresAt", "lastUsedAt", "creationMethod", "parentId"} {
		if _, ok := m[k]; ok {
			t.Errorf("snapshot DTO emits optional key %q while it has no value (body %s)", k, raw)
		}
	}

	// The declaration order is the emitted order, because the goldens depend on
	// it. Walk the keys and assert the required ones are in order.
	var order []string
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	if _, err := dec.Token(); err != nil {
		t.Fatalf("token: %v", err)
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatalf("token: %v", err)
		}
		k, _ := tok.(string)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatalf("decode %q: %v", k, err)
		}
		order = append(order, k)
	}
	if got, want := strings.Join(order, ","), strings.Join(required, ","); got != want {
		t.Errorf("snapshot key order = %s, want %s", got, want)
	}

	// The optional fields, when set, are emitted with the SDK's names/types.
	full := dto
	full.Regions = []string{"iad1", "sfo1"}
	full.ExpiresAt = ptr(int64(1700000009000))
	full.LastUsedAt = ptr(int64(1700000005000))
	full.CreationMethod = "snapshot"
	full.ParentID = "snap-0"
	raw, err = json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal full: %v", err)
	}
	for _, want := range []string{`"regions":["iad1","sfo1"]`, `"expiresAt":1700000009000`,
		`"lastUsedAt":1700000005000`, `"creationMethod":"snapshot"`, `"parentId":"snap-0"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("snapshot DTO body %s lacks %s", raw, want)
		}
	}

	// Time conversion is UnixMilli, not seconds: a `time.Time` field would
	// marshal as an RFC3339 string and the SDK's z.number() would reject it.
	at := time.UnixMilli(1700000000123).UTC()
	if got := snapshotDTO(app.Snapshot{
		ID: "snap-t", SourceSessionID: "sess_a", Region: "iad1",
		Status: app.SnapshotStatusCreated, CreatedAt: at, UpdatedAt: at,
	}); got.CreatedAt != 1700000000123 {
		t.Errorf("createdAt = %d, want 1700000000123 (UnixMilli)", got.CreatedAt)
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
	var got CreateSandboxResponse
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
	if code := errorCode(t, rec); code != CodeBadRequest {
		t.Errorf("error.code = %q, want %q", code, CodeBadRequest)
	}
	if restores := h.store.Restores(); len(restores) != 0 {
		t.Errorf("the refused create restored %v; nothing may be touched", restores)
	}

	// An unknown source type is refused the same way, before any restore.
	body = []byte(`{"projectId":"prj_x","name":"gitty","source":{"type":"git","snapshotId":"` + snap.ID + `"}}`)
	rec = h.post(t, "/v3/sandboxes", body)
	if rec.Code != http.StatusBadRequest || errorCode(t, rec) != CodeBadRequest {
		t.Errorf("source type git: status = %d code = %q, want 400 %q", rec.Code, errorCode(t, rec), CodeBadRequest)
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
		if code := errorCode(t, rec); code != CodeSnapshotNotFound {
			t.Errorf("%s: error.code = %q, want %q", id, code, CodeSnapshotNotFound)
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
	if code := errorCode(t, rec); code != CodeSandboxExists {
		t.Errorf("duplicate create: error.code = %q, want %q", code, CodeSandboxExists)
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
			[]byte(`{"command":"true","args":[]}`), http.StatusGone, CodeSandboxStopped},
		{"stop stale epoch", http.MethodPost, "/v2/sandboxes/sessions/" + stopped.Session.ID + "_2/stop",
			nil, http.StatusGone, CodeSandboxStopped},
		// Snapshotting a session that already ended is the resume signal.
		{"snapshot on stopped", http.MethodPost, "/v2/sandboxes/sessions/" + stopped.Session.ID + "/snapshot",
			nil, http.StatusGone, CodeSandboxStopped},
		// Snapshot-scoped routes: snapshot_not_found, never sandbox_stopped.
		{"get missing snapshot", http.MethodGet, "/v2/sandboxes/snapshots/snap-ghost", nil,
			http.StatusGone, CodeSnapshotNotFound},
		{"delete missing snapshot", http.MethodDelete, "/v2/sandboxes/snapshots/snap-ghost", nil,
			http.StatusGone, CodeSnapshotNotFound},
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
	var got CreateSnapshotResponse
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
		if code := errorCode(t, rec); code != CodeNotImplemented {
			t.Errorf("%s %s: code = %q, want %q", tc.method, tc.target, code, CodeNotImplemented)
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
				sb := parkedSandbox(t, h.harness, "halting", domain.StateStopping)
				return sb.CurrentSessionID()
			},
			status: http.StatusUnprocessableEntity, code: CodeSandboxStopping,
		},
		{
			name: "snapshotting",
			arrange: func(t *testing.T, h *snapshotHarness) string {
				sb := parkedSandbox(t, h.harness, "capturing", domain.StateSnapshotting)
				return sb.CurrentSessionID()
			},
			status: http.StatusUnprocessableEntity, code: CodeSandboxSnapshotting,
		},
		{
			name: "failed",
			arrange: func(t *testing.T, h *snapshotHarness) string {
				sb := parkedSandbox(t, h.harness, "dead", domain.StateFailed)
				return sb.CurrentSessionID()
			},
			status: http.StatusConflict, code: CodeSandboxNotResumable,
		},
		{
			name: "booting",
			arrange: func(t *testing.T, h *snapshotHarness) string {
				sb := parkedSandbox(t, h.harness, "starting", domain.StateBooting)
				return sb.CurrentSessionID()
			},
			status: http.StatusConflict, code: CodeSandboxNotReady,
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

// TestSnapshotHandleErrorsNeverLeakARawError pins the wrap points: every error
// createError produces is an *APIError, so a sentinel that is not mapped would
// still render as the generic 500 rather than reaching a client raw.
func TestSnapshotHandleErrorsNeverLeakARawError(t *testing.T) {
	var apiErr *APIError
	for _, err := range []error{
		app.ErrImageAndSource,
		app.ErrSnapshotNotFound,
		app.ErrSandboxExists,
		errors.New("boom"),
	} {
		if got := createError("sb", err); !errors.As(got, &apiErr) {
			t.Errorf("createError(%v) = %T, want *APIError", err, got)
		}
	}
}
