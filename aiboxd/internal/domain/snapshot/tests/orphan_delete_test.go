package tests

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
)

// TestDeleteOrphanSnapshotsRemovesSnapshotsOfTheDeletedSandbox: the
// deleteOrphanSnapshots=true half of DELETE /v2/sandboxes/{name} reclaims every
// created snapshot captured from the removed sandbox, through the same
// DeleteSnapshot path an explicit delete takes.
func TestDeleteOrphanSnapshotsRemovesSnapshotsOfTheDeletedSandbox(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	repo := repoWith(sb)
	uc := h.newSnapshotter(repo)

	res, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID()))
	if err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}
	snapID := res.Snapshot.ID
	if err := repo.Delete(sb.ID()); err != nil {
		t.Fatalf("repo.Delete: %v", err)
	}

	n, err := uc.DeleteOrphanSnapshots(context.Background(), sb.ID())
	if err != nil {
		t.Fatalf("DeleteOrphanSnapshots: %v", err)
	}
	if n != 1 {
		t.Fatalf("deleted = %d, want 1", n)
	}
	if _, err := uc.GetSnapshot(context.Background(), snapID); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("GetSnapshot after orphan cleanup = %v, want ErrSnapshotNotFound", err)
	}
	if got := h.snapshots.Deleted(); !reflect.DeepEqual(got, []string{snapID}) {
		t.Fatalf("snapshot store deletes = %v, want [%s]", got, snapID)
	}
}

// TestDeleteOrphanSnapshotsKeepsASnapshotAnotherSandboxReferences: a snapshot
// captured from the deleted sandbox that a remaining sandbox still names as its
// currentSnapshotId must survive — deleting it would break the sandbox that
// depends on it.
func TestDeleteOrphanSnapshotsKeepsASnapshotAnotherSandboxReferences(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	repo := repoWith(sb)
	uc := h.newSnapshotter(repo)

	res, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID()))
	if err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}
	snapID := res.Snapshot.ID

	other := sandboxIn(t, sandbox.StateReady)
	if err := other.SetCurrentSnapshot(snapID); err != nil {
		t.Fatalf("SetCurrentSnapshot: %v", err)
	}
	repo.Put(other)
	if err := repo.Delete(sb.ID()); err != nil {
		t.Fatalf("repo.Delete: %v", err)
	}

	n, err := uc.DeleteOrphanSnapshots(context.Background(), sb.ID())
	if err != nil {
		t.Fatalf("DeleteOrphanSnapshots: %v", err)
	}
	if n != 0 {
		t.Fatalf("deleted = %d, want 0: the snapshot is still referenced", n)
	}
	if _, err := uc.GetSnapshot(context.Background(), snapID); err != nil {
		t.Fatalf("referenced snapshot was removed: %v", err)
	}
}

// TestDeleteOrphanSnapshotsLeavesAnotherSandboxsSnapshotsAlone: the cleanup is
// scoped to the sandbox being deleted, never a sweep of the whole registry.
func TestDeleteOrphanSnapshotsLeavesAnotherSandboxsSnapshotsAlone(t *testing.T) {
	h := newHarness()
	sb := h.readySandbox(t)
	repo := repoWith(sb)
	uc := h.newSnapshotter(repo)

	res, err := uc.SnapshotSession(context.Background(), snapshotCommand(sb.CurrentSessionID()))
	if err != nil {
		t.Fatalf("SnapshotSession: %v", err)
	}

	// A snapshot record sourced from a DIFFERENT sandbox.
	foreign := snapshot.Snapshot{
		ID:              "snap-foreign",
		SourceSessionID: "sess-foreign",
		SourceSandboxID: "sb-foreign",
		Region:          "lhr1",
		Image:           "alpine:3.20",
		SizeBytes:       1,
		Status:          snapshot.SnapshotStatusCreated,
	}
	h.registry.Put(foreign)

	if err := repo.Delete(sb.ID()); err != nil {
		t.Fatalf("repo.Delete: %v", err)
	}
	n, err := uc.DeleteOrphanSnapshots(context.Background(), sb.ID())
	if err != nil {
		t.Fatalf("DeleteOrphanSnapshots: %v", err)
	}
	if n != 1 {
		t.Fatalf("deleted = %d, want 1 (only the deleted sandbox's own snapshot)", n)
	}
	if _, err := uc.GetSnapshot(context.Background(), res.Snapshot.ID); !errors.Is(err, snapshot.ErrSnapshotNotFound) {
		t.Fatalf("own snapshot = %v, want ErrSnapshotNotFound", err)
	}
	if _, err := uc.GetSnapshot(context.Background(), "snap-foreign"); err != nil {
		t.Fatalf("foreign sandbox's snapshot was removed: %v", err)
	}
}
