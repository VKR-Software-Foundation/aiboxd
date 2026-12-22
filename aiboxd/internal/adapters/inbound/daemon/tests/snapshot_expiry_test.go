package tests

import (
	"aiboxd/internal/adapters/inbound/daemon"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestExpiredSnapshotIsGoneFromTheWire pins that a snapshot whose retention
// deadline has passed is reported as snapshot_not_found on GET and omitted from
// LIST, like a deleted one.
func TestExpiredSnapshotIsGoneFromTheWire(t *testing.T) {
	h := newSnapshotHarness(t)
	created := h.create(t, "expiring")
	rec := h.snapshotSession(t, created.Session.ID, []byte(`{"expiration":1}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("snapshot with 1ms expiration: status = %d; body %s", rec.Code, rec.Body.String())
	}
	var body daemon.CreateSnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	h.clock.Advance(time.Second)

	rec = h.get(t, "/v2/sandboxes/snapshots/"+body.Snapshot.ID)
	if rec.Code != http.StatusGone {
		t.Fatalf("get expired: status = %d, want 410; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != httpx.CodeSnapshotNotFound {
		t.Errorf("get expired: error.code = %q, want %q", code, httpx.CodeSnapshotNotFound)
	}

	rec = h.get(t, "/v2/sandboxes/snapshots")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: status = %d; body %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), body.Snapshot.ID) {
		t.Errorf("list body %s still names expired snapshot %q", rec.Body.String(), body.Snapshot.ID)
	}
}

// TestDeleteExpiredSnapshotReclaimsDisk pins that a DELETE of an expired id
// still answers 410 snapshot_not_found AND reclaims the rootfs copy: hiding a
// record from the wire is not the same as reclaiming its disk.
func TestDeleteExpiredSnapshotReclaimsDisk(t *testing.T) {
	h := newSnapshotHarness(t)
	created := h.create(t, "expiring-delete")
	rec := h.snapshotSession(t, created.Session.ID, []byte(`{"expiration":1}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("snapshot with 1ms expiration: status = %d; body %s", rec.Code, rec.Body.String())
	}
	var body daemon.CreateSnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	h.clock.Advance(time.Second)
	if !h.store.HasSnapshot(body.Snapshot.ID) {
		t.Fatal("setup: the expired snapshot's disk is missing before DELETE")
	}

	rec = h.do(t, http.MethodDelete, "/v2/sandboxes/snapshots/"+body.Snapshot.ID, nil)
	if rec.Code != http.StatusGone {
		t.Fatalf("delete expired: status = %d, want 410; body %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != httpx.CodeSnapshotNotFound {
		t.Errorf("delete expired: error.code = %q, want %q", code, httpx.CodeSnapshotNotFound)
	}
	if h.store.HasSnapshot(body.Snapshot.ID) {
		t.Fatal("DELETE of an expired snapshot left its disk behind")
	}
	if got := h.store.Deleted(); len(got) != 1 || got[0] != body.Snapshot.ID {
		t.Errorf("store Delete calls = %v, want [%s]", got, body.Snapshot.ID)
	}
}
