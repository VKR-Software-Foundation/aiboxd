package tests

import (
	"aiboxd/internal/adapters/outbound/client"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// The client half of snapshots: the snapshot routes, and the fields a create-from-
// snapshot and a stop-with-snapshot carry.
//
// The bodies below are written by hand, not imported from internal/adapters/inbound/daemon, for the
// reason the package comment gives: a client that borrowed the server's types
// could not notice the server changing. Their SHAPE is the SDK's (validators.js:
// client.Snapshot requires id, sourceSessionId, region, status, sizeBytes, createdAt,
// updatedAt; the optional half is regions, expiresAt, lastUsedAt,
// creationMethod, parentId).

// snapshotJSON is one created snapshot, every REQUIRED field present and the
// status the create route reports.
const snapshotJSON = `{"id":"snap_7","sourceSessionId":"sess_sb-7","region":"iad1",` +
	`"status":"created","sizeBytes":1048576,"createdAt":1700000000000,` +
	`"updatedAt":1700000000001,"creationMethod":"snapshot"}`

// createSnapshotBody is POST .../snapshot's 200 body (CreateSnapshotResponse):
// the snapshot AND the session the stop produced.
const createSnapshotBody = `{"snapshot":` + snapshotJSON + `,` +
	`"session":{"id":"sess_sb-7","memory":256,"vcpus":1,"region":"iad1",` +
	`"timeout":60000,"status":"stopped","requestedAt":1700000000000,` +
	`"createdAt":1700000000000,"cwd":"/vercel/sandbox","updatedAt":1700000000001,` +
	`"stopReason":"snapshot","stoppedAt":1700000000001,"snapshottedAt":1700000000001}}`

// snapshotsBody is GET /v2/sandboxes/snapshots' 200 body (SnapshotsResponse).
// pagination.next is null with the key PRESENT, which is the wire's rule.
const snapshotsBody = `{"snapshots":[` + snapshotJSON + `],` +
	`"pagination":{"count":1,"next":null}}`

// TestSnapshotPostsTheSessionRouteAndDecodesBothHalves proves the request is
// the session-scoped route and that BOTH halves come back: the snapshot a caller
// then names, and the session the stop left behind (which carries the fields a
// resume decision reads).
//
// MUTATION: post to /v2/sandboxes/snapshots → red on the path, because that
// route is the list; drop the session decode → red, because the caller loses the
// stopped epoch.
func TestSnapshotPostsTheSessionRouteAndDecodesBothHalves(t *testing.T) {
	var gotPath, gotMethod, gotBody string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, createSnapshotBody)
	})

	snap, sess, err := c.Snapshot(context.Background(), "sess_sb-7", nil)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v2/sandboxes/sessions/sess_sb-7/snapshot" {
		t.Errorf("Snapshot sent %s %s, want POST /v2/sandboxes/sessions/sess_sb-7/snapshot",
			gotMethod, gotPath)
	}
	if gotBody != "" && strings.Contains(gotBody, "expiration") {
		t.Errorf("Snapshot with no expiration sent %q; the SDK omits the key when the "+
			"request set none (session.js:569-582)", gotBody)
	}
	if snap.ID != "snap_7" {
		t.Errorf("Snapshot.ID = %q, want snap_7: a caller names this id in a delete or a "+
			"create-from-snapshot", snap.ID)
	}
	if snap.SourceSessionID != "sess_sb-7" || snap.Status != "created" ||
		snap.SizeBytes != 1048576 {
		t.Errorf("the decoded snapshot lost required fields: %+v", snap)
	}
	if snap.CreatedAt != 1700000000000 || snap.UpdatedAt != 1700000000001 {
		t.Errorf("snapshot times decoded as createdAt=%d updatedAt=%d, want millisecond "+
			"values", snap.CreatedAt, snap.UpdatedAt)
	}
	if snap.CreationMethod != "snapshot" {
		t.Errorf("CreationMethod = %q, want snapshot", snap.CreationMethod)
	}
	if sess.ID != "sess_sb-7" || sess.Status != "stopped" {
		t.Errorf("the session half decoded as %+v, want the stopped session", sess)
	}
	if sess.StopReason != "snapshot" || sess.StoppedAt == nil ||
		*sess.StoppedAt != 1700000000001 || sess.SnapshottedAt == nil ||
		*sess.SnapshottedAt != 1700000000001 {
		t.Errorf("the session's snapshot fields were not decoded: %+v", sess)
	}
}

// TestSnapshotSendsTheExpirationWhenGiven: `{expiration}` is the SDK's body
// (session.js:569-582). A client that dropped it would ask for a snapshot that
// never expires and report success.
//
// MUTATION: ignore the argument → red, because the body then carries no
// expiration.
func TestSnapshotSendsTheExpirationWhenGiven(t *testing.T) {
	var gotBody map[string]any
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		io.WriteString(w, createSnapshotBody)
	})

	exp := int64(3600_000)
	if _, _, err := c.Snapshot(context.Background(), "sess_sb-7", &exp); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if got, ok := gotBody["expiration"].(float64); !ok || int64(got) != exp {
		t.Errorf("the snapshot body has expiration=%v, want %d: %v", gotBody["expiration"],
			exp, gotBody)
	}
}

// TestGetSnapshotReadsTheWrappedBody: SnapshotResponse nests the snapshot under
// "snapshot", so a flat decode yields an empty id rather than an error.
//
// MUTATION: decode the body into a client.Snapshot directly → red, because ID is "".
func TestGetSnapshotReadsTheWrappedBody(t *testing.T) {
	var gotPath, gotMethod string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		io.WriteString(w, `{"snapshot":`+snapshotJSON+`}`)
	})

	snap, err := c.GetSnapshot(context.Background(), "snap_7")
	if err != nil {
		t.Fatalf("GetSnapshot: %v", err)
	}
	if gotMethod != http.MethodGet || gotPath != "/v2/sandboxes/snapshots/snap_7" {
		t.Errorf("GetSnapshot sent %s %s, want GET /v2/sandboxes/snapshots/snap_7",
			gotMethod, gotPath)
	}
	if snap.ID != "snap_7" {
		t.Errorf("Snapshot.ID = %q, want snap_7: the client did not unwrap the snapshot key",
			snap.ID)
	}
}

// TestListSnapshotsReadsTheArrayAndPagination: the list body has two keys, and
// the array is the answer. A client that decoded the body into a bare slice
// would fail on the object.
//
// MUTATION: decode into []client.Snapshot → red, because the body is an object.
func TestListSnapshotsReadsTheArrayAndPagination(t *testing.T) {
	var gotPath string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		io.WriteString(w, snapshotsBody)
	})

	snaps, err := c.ListSnapshots(context.Background())
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	if gotPath != "/v2/sandboxes/snapshots" {
		t.Errorf("ListSnapshots asked for %s, want /v2/sandboxes/snapshots", gotPath)
	}
	if len(snaps) != 1 || snaps[0].ID != "snap_7" {
		t.Errorf("ListSnapshots = %+v, want the one snapshot", snaps)
	}
}

// TestListSnapshotsOfNothingIsAnEmptyList: an empty answer must decode to an
// empty slice, not to an error and not to a nil a caller might dereference.
func TestListSnapshotsOfNothingIsAnEmptyList(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"snapshots":[],"pagination":{"count":0,"next":null}}`)
	})

	snaps, err := c.ListSnapshots(context.Background())
	if err != nil {
		t.Fatalf("ListSnapshots: %v", err)
	}
	if len(snaps) != 0 {
		t.Errorf("ListSnapshots of nothing = %+v, want empty", snaps)
	}
}

// TestDeleteSnapshotUsesDELETEAndReturnsTheDeletedRecord: the route answers the
// record with status "deleted", which is what a CLI prints.
//
// MUTATION: send GET (or POST) → red on the method, because the route is
// method-scoped.
func TestDeleteSnapshotUsesDELETEAndReturnsTheDeletedRecord(t *testing.T) {
	var gotPath, gotMethod string
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		io.WriteString(w, `{"snapshot":{"id":"snap_7","sourceSessionId":"sess_sb-7",`+
			`"region":"iad1","status":"deleted","sizeBytes":1048576,`+
			`"createdAt":1700000000000,"updatedAt":1700000000002}}`)
	})

	snap, err := c.DeleteSnapshot(context.Background(), "snap_7")
	if err != nil {
		t.Fatalf("DeleteSnapshot: %v", err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/v2/sandboxes/snapshots/snap_7" {
		t.Errorf("DeleteSnapshot sent %s %s, want DELETE /v2/sandboxes/snapshots/snap_7",
			gotMethod, gotPath)
	}
	if snap.ID != "snap_7" || snap.Status != "deleted" {
		t.Errorf("DeleteSnapshot = %+v, want the record reporting status deleted", snap)
	}
}

// TestSnapshotRoutesReportATypedGone: a missing or already-deleted snapshot is
// 410 snapshot_not_found on all four routes. The CLI branches on the CODE (it is
// the same status as sandbox_stopped, and a client that matched on 410 alone
// would tell an operator to resume a snapshot), so the error must be *client.Error with
// both fields.
//
// MUTATION: return a formatted error (or the plain status) → red on the As, and
// errors.Is(err, &client.Error{Code: client.CodeSnapshotNotFound}) becomes false.
func TestSnapshotRoutesReportATypedGone(t *testing.T) {
	gone := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusGone)
		io.WriteString(w, `{"error":{"code":"snapshot_not_found","message":"no such snapshot"}}`)
	}
	c := newClient(t, gone)
	ctx := context.Background()

	calls := map[string]func() error{
		"GetSnapshot":    func() error { _, err := c.GetSnapshot(ctx, "snap_gone"); return err },
		"DeleteSnapshot": func() error { _, err := c.DeleteSnapshot(ctx, "snap_gone"); return err },
		"Snapshot":       func() error { _, _, err := c.Snapshot(ctx, "sess_gone", nil); return err },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			err := call()
			var apiErr *client.Error
			if !errors.As(err, &apiErr) {
				t.Fatalf("%s error is %T (%v), want *client.Error with Status and Code", name, err, err)
			}
			if apiErr.Status != http.StatusGone || apiErr.Code != client.CodeSnapshotNotFound {
				t.Errorf("%s error = %d %q, want 410 %q", name, apiErr.Status, apiErr.Code,
					client.CodeSnapshotNotFound)
			}
			if !errors.Is(err, &client.Error{Code: client.CodeSnapshotNotFound}) {
				t.Errorf("errors.Is(err, &client.Error{Code: client.CodeSnapshotNotFound}) is false for %s; "+
					"a verb cannot single out the snapshot refusal", name)
			}
		})
	}
}

// TestCreateFromSnapshotSendsSourceAndNoImage: the create request models the
// SDK's `source` (api-client.js:169-198) and the body carries it INSTEAD of an
// image. The server rejects an image beside a source, so a client that sent both
// would turn every create-from-snapshot into a 400.
//
// MUTATION: send image beside source → red on the absence assertion.
func TestCreateFromSnapshotSendsSourceAndNoImage(t *testing.T) {
	var gotBody map[string]any
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		io.WriteString(w, createBody)
	})

	_, err := c.Create(context.Background(), client.CreateRequest{
		ProjectID: "prj_1",
		Source:    &client.CreateSource{Type: "snapshot", SnapshotID: "snap_7"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	src, ok := gotBody["source"].(map[string]any)
	if !ok {
		t.Fatalf("the create body has no source object: %v", gotBody)
	}
	if src["type"] != "snapshot" || src["snapshotId"] != "snap_7" {
		t.Errorf("the create body's source = %v, want {type:snapshot, snapshotId:snap_7}", src)
	}
	if _, has := gotBody["image"]; has {
		t.Errorf("the create body carries image beside a source: %v; the route refuses both",
			gotBody)
	}
}

// TestSandboxCarriesTheCurrentSnapshotID: GET reports the snapshot from which
// the sandbox was created, and a later delete must be able to name it.
//
// MUTATION: drop the field → red, because a decoded sandbox loses it.
func TestSandboxCarriesTheCurrentSnapshotID(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"sandbox":{"name":"sb-7","persistent":false,`+
			`"createdAt":1,"updatedAt":2,"currentSessionId":"sess_sb-7",`+
			`"currentSnapshotId":"snap_7","status":"running"},`+
			`"session":{"id":"sess_sb-7","memory":256,"vcpus":1,"region":"iad1",`+
			`"timeout":60000,"status":"running","requestedAt":1,"createdAt":1,`+
			`"cwd":"/vercel/sandbox","updatedAt":2,"sourceSnapshotId":"snap_7"},`+
			`"routes":[]}`)
	})

	sb, err := c.Get(context.Background(), "sb-7")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if sb.CurrentSnapshotID != "snap_7" {
		t.Errorf("Sandbox.CurrentSnapshotID = %q, want snap_7", sb.CurrentSnapshotID)
	}
}

// TestStopSurfacesTheSnapshottedSession: a stop that preserved a disk reports
// stopReason, stoppedAt and snapshottedAt, and the response may carry the
// sandbox and snapshot too. The client decodes them when present and stays
// silent when they are not.
//
// MUTATION: drop the fields → red; a caller then cannot tell a snapshot stop
// from a discard.
func TestStopSurfacesTheSnapshottedSession(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"session":{"id":"sess_sb-7","memory":256,"vcpus":1,`+
			`"region":"iad1","timeout":60000,"status":"stopped","requestedAt":1,`+
			`"createdAt":1,"cwd":"/vercel/sandbox","updatedAt":9,`+
			`"stopReason":"snapshot","stoppedAt":9,"snapshottedAt":9},`+
			`"sandbox":{"name":"sb-7","persistent":false,"createdAt":1,"updatedAt":9,`+
			`"currentSessionId":"sess_sb-7","currentSnapshotId":"snap_7","status":"stopped"},`+
			`"snapshot":`+snapshotJSON+`}`)
	})

	res, err := c.StopResult(context.Background(), "sess_sb-7")
	if err != nil {
		t.Fatalf("StopResult: %v", err)
	}
	if res.Session.StopReason != "snapshot" || res.Session.StoppedAt == nil ||
		res.Session.SnapshottedAt == nil {
		t.Errorf("the stop result lost the session's snapshot fields: %+v", res.Session)
	}
	if res.Snapshot == nil || res.Snapshot.ID != "snap_7" {
		t.Errorf("the stop result lost the snapshot the response carried: %+v", res.Snapshot)
	}
}

// TestStopResultOfAPlainStopHasNoSnapshot: the daemon answers a session-only
// body today. The snapshot must be nil there rather than a zero record, or a
// caller would print an empty id.
func TestStopResultOfAPlainStopHasNoSnapshot(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, stopBody)
	})

	res, err := c.StopResult(context.Background(), "sess_sb-7")
	if err != nil {
		t.Fatalf("StopResult: %v", err)
	}
	if res.Snapshot != nil {
		t.Errorf("StopResult.Snapshot = %+v, want nil for a session-only body", res.Snapshot)
	}
	if res.Session.ID != "sess_sb-7" || res.Session.Status != "stopped" {
		t.Errorf("StopResult.Session = %+v, want the stopped session", res.Session)
	}
}
