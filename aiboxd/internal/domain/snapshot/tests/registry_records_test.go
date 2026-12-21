package tests

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"aiboxd/internal/domain/snapshot"
)

// TestSnapshotRegistryRecordsIncludeDeletedSorted pins Records returns every
// record including deleted ones, sorted by id.
func TestSnapshotRegistryRecordsIncludeDeletedSorted(t *testing.T) {
	r := snapshot.NewSnapshotRegistry()
	for _, id := range []string{"snap-c", "snap-a", "snap-b"} {
		r.Put(snapshot.Snapshot{ID: id, Status: snapshot.SnapshotStatusCreated})
	}
	if _, err := r.MarkDeleted("snap-b"); err != nil {
		t.Fatalf("MarkDeleted: %v", err)
	}
	recs := r.Records()
	var got []string
	for _, s := range recs {
		got = append(got, s.ID)
	}
	if want := []string{"snap-a", "snap-b", "snap-c"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Records ids = %v, want %v", got, want)
	}
	if recs[1].Status != snapshot.SnapshotStatusDeleted {
		t.Fatalf("snap-b status = %q, want deleted", recs[1].Status)
	}
}

// TestSnapshotRegistryLoadRestoresAndValidates pins Load accepts valid records
// (created and deleted), rejects malformed ids and unknown statuses, and keeps
// the existing visibility semantics for expired-created records.
func TestSnapshotRegistryLoadRestoresAndValidates(t *testing.T) {
	now := time.Now().UTC()
	recs := []snapshot.Snapshot{
		{ID: "snap-created", Status: snapshot.SnapshotStatusCreated, CreatedAt: now, UpdatedAt: now},
		{ID: "snap-deleted", Status: snapshot.SnapshotStatusDeleted, CreatedAt: now, UpdatedAt: now},
		{ID: "snap-expired", Status: snapshot.SnapshotStatusCreated, CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(-time.Hour)},
	}
	r := snapshot.NewSnapshotRegistry()
	if err := r.Load(recs); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, err := r.Get("snap-created"); err != nil {
		t.Fatalf("Get(snap-created): %v", err)
	}
	if _, err := r.Get("snap-deleted"); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("Get(snap-deleted) = %v, want ErrSnapshotNotFound", err)
	}
	if _, err := r.Get("snap-expired"); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("Get(snap-expired) = %v, want ErrSnapshotNotFound (expired hidden)", err)
	}
	live, err := r.Live()
	if err != nil {
		t.Fatalf("Live: %v", err)
	}
	if want := []string{"snap-created"}; !reflect.DeepEqual(live, want) {
		t.Fatalf("Live = %v, want %v", live, want)
	}
	if got, err := r.GetIncludingDeleted("snap-deleted"); err != nil || got.Status != snapshot.SnapshotStatusDeleted {
		t.Fatalf("GetIncludingDeleted(snap-deleted) = %+v, %v", got, err)
	}
	if got := len(r.Records()); got != 3 {
		t.Fatalf("Records len = %d, want 3 (all records restored)", got)
	}

	// Reject invalid ids and unknown statuses without applying partial state.
	for _, bad := range []snapshot.Snapshot{
		{ID: "../escape", Status: snapshot.SnapshotStatusCreated},
		{ID: "a_b", Status: snapshot.SnapshotStatusCreated},
		{ID: "", Status: snapshot.SnapshotStatusCreated},
		{ID: "snap-bad-status", Status: snapshot.SnapshotStatus("weird")},
	} {
		r2 := snapshot.NewSnapshotRegistry()
		if err := r2.Load([]snapshot.Snapshot{
			{ID: "snap-ok", Status: snapshot.SnapshotStatusCreated},
			bad,
		}); err == nil {
			t.Errorf("Load with %+v = nil, want error", bad)
		}
		if len(r2.Records()) != 0 {
			t.Errorf("Load with %+v applied partial state: %+v", bad, r2.Records())
		}
	}
}

// TestSnapshotRegistryOnChangeFiresAfterPutAndMarkDeleted pins the persistence
// hook: Put and MarkDeleted fire it once, a refused MarkDeleted fires nothing,
// and the hook runs outside the registry lock (it calls List itself).
func TestSnapshotRegistryOnChangeFiresAfterPutAndMarkDeleted(t *testing.T) {
	r := snapshot.NewSnapshotRegistry()
	calls := 0
	r.SetOnChange(func() {
		calls++
		_, _ = r.List()
		_ = r.Records()
	})
	r.Put(snapshot.Snapshot{ID: "snap-1", Status: snapshot.SnapshotStatusCreated})
	if calls != 1 {
		t.Fatalf("Put hook calls = %d, want 1", calls)
	}
	if _, err := r.MarkDeleted("snap-1"); err != nil {
		t.Fatalf("MarkDeleted: %v", err)
	}
	if calls != 2 {
		t.Fatalf("MarkDeleted hook calls = %d, want 2", calls)
	}
	if _, err := r.MarkDeleted("snap-missing"); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("MarkDeleted(missing) = %v, want ErrSnapshotNotFound", err)
	}
	if calls != 2 {
		t.Fatalf("refused MarkDeleted hook calls = %d, want still 2", calls)
	}
}

// TestSnapshotValidateSnapshotIDIsForwarded pins the facade helper the state
// adapter validates manifest ids with.
func TestSnapshotValidateSnapshotIDIsForwarded(t *testing.T) {
	if err := snapshot.ValidateSnapshotID("snap-1"); err != nil {
		t.Fatalf("ValidateSnapshotID(snap-1): %v", err)
	}
	for _, bad := range []string{"", ".", "..", "../x", "a_b", "a/b"} {
		if err := snapshot.ValidateSnapshotID(bad); err == nil {
			t.Errorf("ValidateSnapshotID(%q) = nil, want error", bad)
		}
	}
}
