package tests

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"aiboxd/internal/domain/snapshot"
)

// TestSnapshotRegistryHidesExpired pins that a non-zero ExpiresAt in the past
// makes a snapshot invisible to the client-facing readers, while a zero or
// future deadline stays visible and the raw record is still readable by the
// delete-response reader.
func TestSnapshotRegistryHidesExpired(t *testing.T) {
	r := snapshot.NewSnapshotRegistry()
	now := time.Now().UTC()
	r.Put(snapshot.Snapshot{ID: "snap-zero", Status: snapshot.SnapshotStatusCreated})
	r.Put(snapshot.Snapshot{
		ID:        "snap-future",
		Status:    snapshot.SnapshotStatusCreated,
		ExpiresAt: now.Add(time.Hour),
	})
	r.Put(snapshot.Snapshot{
		ID:        "snap-expired",
		Status:    snapshot.SnapshotStatusCreated,
		ExpiresAt: now.Add(-time.Hour),
	})

	for _, id := range []string{"snap-zero", "snap-future"} {
		if _, err := r.Get(id); err != nil {
			t.Errorf("Get(%s) = %v, want the visible record", id, err)
		}
	}
	if _, err := r.Get("snap-expired"); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Errorf("Get(expired) = %v, want ErrSnapshotNotFound", err)
	}

	all, err := r.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var ids []string
	for _, s := range all {
		ids = append(ids, s.ID)
	}
	if want := []string{"snap-future", "snap-zero"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("List ids = %v, want %v (expired hidden)", ids, want)
	}

	live, err := r.Live()
	if err != nil {
		t.Fatalf("Live: %v", err)
	}
	if want := []string{"snap-future", "snap-zero"}; !reflect.DeepEqual(live, want) {
		t.Errorf("Live ids = %v, want %v (expired hidden)", live, want)
	}

	if got, err := r.GetIncludingDeleted("snap-expired"); err != nil || got.ID != "snap-expired" {
		t.Errorf("GetIncludingDeleted(expired) = %+v, %v; want the raw record", got, err)
	}
}
