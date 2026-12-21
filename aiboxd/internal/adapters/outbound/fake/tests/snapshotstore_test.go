package tests

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/snapshot"
)

// The fake SnapshotStore has to be OBSERVABLE, not merely callable: app tests
// assert that a restored disk exists and that a snapshot holds what the service
// wrote, and neither can be seen through a recorder of method names alone. So the
// fake keeps an in-memory tree (snapshot disks and manifests, and the writable it
// restores) and exposes it.
func TestFakeSnapshotStoreRecordsAndTrees(t *testing.T) {
	rec := fake.NewRecorder()
	s := fake.NewSnapshotStore(rec)
	ctx := context.Background()

	meta := []byte(`{"id":"snap-1"}`)
	size, err := s.Create(ctx, "snap-1", "sb-1", meta)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if size <= 0 {
		t.Errorf("Create size = %d, want a positive size", size)
	}
	if got := s.SnapshotMeta("snap-1"); string(got) != string(meta) {
		t.Errorf("SnapshotMeta = %q, want %q", got, meta)
	}
	if !s.HasSnapshot("snap-1") {
		t.Error("HasSnapshot(snap-1) = false after Create")
	}

	path, err := s.Restore(ctx, "snap-1", "sb-2")
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if path == "" {
		t.Fatal("Restore returned no writable path")
	}
	if got := s.RestoredWritable("sb-2"); got != path {
		t.Errorf("RestoredWritable(sb-2) = %q, want the path Restore returned %q", got, path)
	}
	// The snapshot is immutable: a restore does not consume it.
	if !s.HasSnapshot("snap-1") {
		t.Error("Restore consumed the snapshot")
	}
	// A restore is recorded WITH its source, so an app test can prove
	// create-from-snapshot used the snapshot rather than the image.
	if got := s.Restores(); len(got) != 1 || got[0] != (fake.RestoreCall{SnapshotID: "snap-1", SandboxID: "sb-2"}) {
		t.Errorf("Restores() = %+v", got)
	}

	if err := s.Delete(ctx, "snap-1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if s.HasSnapshot("snap-1") {
		t.Error("snapshot survived Delete")
	}

	want := []string{"snapshot.Create", "snapshot.Restore", "snapshot.Delete"}
	if got := rec.Calls(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if got := s.Created(); len(got) != 1 || got[0] != (fake.CreateCall{SnapshotID: "snap-1", SandboxID: "sb-1"}) {
		t.Errorf("Created() = %+v", got)
	}
	if got := s.Deleted(); !reflect.DeepEqual(got, []string{"snap-1"}) {
		t.Errorf("Deleted() = %v", got)
	}

	// Error injection, one verb at a time, so a caller's branch can be driven.
	boom := errors.New("boom")
	s.CreateErr, s.RestoreErr, s.DeleteErr = boom, boom, boom
	if _, err := s.Create(ctx, "snap-2", "sb-1", nil); !errors.Is(err, boom) {
		t.Errorf("Create err = %v, want boom", err)
	}
	// A failed Create leaves NO snapshot: the real store removes the partial
	// directory, and an app test that read a snapshot after a failed create
	// would be asserting a state the production path cannot reach.
	if s.HasSnapshot("snap-2") {
		t.Error("a failed Create left a snapshot behind")
	}
	if _, err := s.Restore(ctx, "snap-1", "sb-3"); !errors.Is(err, boom) {
		t.Errorf("Restore err = %v, want boom", err)
	}
	if err := s.Delete(ctx, "snap-1"); !errors.Is(err, boom) {
		t.Errorf("Delete err = %v, want boom", err)
	}
}

// TestFakeSnapshotStoreRestoreOfMissingIsRefused: a restore names a snapshot,
// and one that does not exist must fail like the real store rather than mint a
// writable from nothing.
func TestFakeSnapshotStoreRestoreOfMissingIsRefused(t *testing.T) {
	s := fake.NewSnapshotStore(fake.NewRecorder())
	if _, err := s.Restore(context.Background(), "snap-missing", "sb-1"); err == nil {
		t.Fatal("Restore of a missing snapshot = nil error, want a refusal")
	}
}

var _ snapshot.SnapshotStore = (*fake.SnapshotStore)(nil)
