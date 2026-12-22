package tests

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/inbound/daemon/handlers"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
)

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
		p, rt, err := h.srv.Lookup(httptest.NewRequest(tc.method, tc.target, nil))
		if err != nil {
			t.Errorf("%s %s: lookup: %v", tc.method, tc.target, err)
			continue
		}
		if rt.Pattern != tc.pattern || rt.Method != tc.method {
			t.Errorf("%s %s resolved to %s %s, want %s", tc.method, tc.target, rt.Method, rt.Pattern, tc.pattern)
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
	if _, rt, err := h.srv.Lookup(httptest.NewRequest(http.MethodPost, "/v2/sandboxes/snapshots", nil)); err == nil {
		t.Errorf("POST /v2/sandboxes/snapshots resolved to %s %s; there is no such route", rt.Method, rt.Pattern)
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
	var body daemon.CreateSnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	snap := body.Snapshot
	if snap.ID == "" {
		t.Fatal("snapshot.id is empty")
	}
	if snap.Status != string(snapshot.SnapshotStatusCreated) {
		t.Errorf("snapshot.status = %q, want %q", snap.Status, snapshot.SnapshotStatusCreated)
	}
	if snap.SourceSessionID != created.Session.ID {
		t.Errorf("snapshot.sourceSessionId = %q, want %q", snap.SourceSessionID, created.Session.ID)
	}
	if snap.Region != handlers.DefaultRegion {
		t.Errorf("snapshot.region = %q, want %q", snap.Region, handlers.DefaultRegion)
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
	if got := body.Session.StopReason; got != sandbox.StopReasonSnapshot {
		t.Errorf("session.stopReason = %q, want %q", got, sandbox.StopReasonSnapshot)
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

// TestSnapshotDTOCarriesEveryZodField asserts the snapshot DTO emits every key
// validators.js:118-135 REQUIRES, in declaration order, with optional fields
// omitted while unset.
func TestSnapshotDTOCarriesEveryZodField(t *testing.T) {
	required := []string{"id", "sourceSessionId", "region", "status",
		"sizeBytes", "createdAt", "updatedAt"}

	dto := daemon.SnapshotDTO{
		ID:              "snap-1",
		SourceSessionID: "sess_a",
		Region:          "iad1",
		Status:          string(snapshot.SnapshotStatusCreated),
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
	if got := handlers.SnapshotDTOFor(snapshot.Snapshot{
		ID: "snap-t", SourceSessionID: "sess_a", Region: "iad1",
		Status: snapshot.SnapshotStatusCreated, CreatedAt: at, UpdatedAt: at,
	}); got.CreatedAt != 1700000000123 {
		t.Errorf("createdAt = %d, want 1700000000123 (UnixMilli)", got.CreatedAt)
	}
}

// TestSnapshotHandleErrorsNeverLeakARawError pins the wrap points: every error
// createError produces is an *APIError, so a sentinel that is not mapped would
// still render as the generic 500 rather than reaching a client raw.
func TestSnapshotHandleErrorsNeverLeakARawError(t *testing.T) {
	var apiErr *httpx.APIError
	for _, err := range []error{
		sandbox.ErrImageAndSource,
		snapshot.ErrSnapshotNotFound,
		sandbox.ErrSandboxExists,
		errors.New("boom"),
	} {
		if got := handlers.CreateError("sb", err); !errors.As(got, &apiErr) {
			t.Errorf("createError(%v) = %T, want *APIError", err, got)
		}
	}
}

// TestStopErrorRefusesNoFailedState keeps the dispatcher honest: no stop error maps
// a Failed state to a permanent refusal, because that is the state cleanup exists
// for.
func TestStopErrorRefusesNoFailedState(t *testing.T) {
	err := handlers.StopError(sandbox.ErrProcessSurvived, "sess-x")
	if err == nil {
		t.Fatal("stopError returned nil for a surviving process")
	}
	apiErr, ok := err.(*httpx.APIError)
	if !ok || apiErr.Err.Code == httpx.CodeSandboxNotResumable {
		t.Fatalf("stopError(ErrProcessSurvived) = %#v; a surviving VMM is cleanable, not terminal", err)
	}
}
