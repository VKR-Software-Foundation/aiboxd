package app

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/adapters/fake"
	"aiboxd/internal/domain"
)

// The ORDERING INVARIANT: DeleteSnapshot holds "snapshot:<id>" and then takes
// each referencing sandbox's lock; CreateSandbox's from-snapshot path must take
// the snapshot lock BEFORE the new sandbox's lock. Without it the two raced
// freely: the create resolved the record, then Restore ran while the delete
// RemoveAll'd the tree (a 500 after side effects), or the create finished after
// clearReferences scanned and stored a dangling currentSnapshotId.
//
// These tests prove the serialization by HOLDING the store call, which is the
// only way to place the race deterministically.

// blockingSnapshots swaps the harness's store for one whose calls can be parked.
func (h *harness) blockingSnapshots() *fake.BlockingSnapshotStore {
	b := &fake.BlockingSnapshotStore{SnapshotStore: h.snapshots}
	h.blockingStore = b
	return b
}

// TestDeleteSnapshotWaitsForACreateHoldingTheSnapshot is that race, in the
// direction "create first": a create-from-snapshot is inside
// Restore when the delete arrives. The delete must WAIT for the create — the
// order is snapshot lock, then sandbox lock — rather than removing the tree under
// a restore.
func TestDeleteSnapshotWaitsForACreateHoldingTheSnapshot(t *testing.T) {
	h := newHarness()
	src := h.seedSnapshot(t, Snapshot{ID: "snap-src", Image: "alpine:3.20"})
	first, err := h.uc.CreateSandbox(context.Background(), createFromSnapshotCommand(src.ID))
	if err != nil {
		t.Fatalf("setup create: %v", err)
	}
	// The SECOND create must store into the repo so the assertion below can read
	// it back.
	repo := NewRepo()
	repo.Put(first)
	svc := h.newSnapshotter(repo)

	entered := make(chan struct{})
	releaseRestore := make(chan struct{})
	var once sync.Once
	blocking := h.blockingSnapshots()
	blocking.BeforeRestore = func(_, _ string) {
		once.Do(func() {
			close(entered)
			<-releaseRestore
		})
	}
	// The SECOND create is a different command but the same use case, so rebuild
	// it over the Deps that carry the blocking store.
	uc := NewCreateSandbox(h.depsWithRepo(repo))

	createDone := make(chan error, 1)
	go func() {
		cmd := createFromSnapshotCommand(src.ID)
		cmd.ID = "sb-racing"
		_, err := uc.CreateSandbox(context.Background(), cmd)
		createDone <- err
	}()

	select {
	case <-entered:
	case err := <-createDone:
		t.Fatalf("the create finished before reaching Restore (err=%v, calls=%v): the blocking "+
			"store is not the one the use case was wired with", err, h.calls())
	case <-time.After(5 * time.Second):
		t.Fatal("the create never reached Restore")
	}

	deleteDone := make(chan error, 1)
	go func() {
		_, err := svc.DeleteSnapshot(context.Background(), src.ID)
		deleteDone <- err
	}()

	// THE ASSERTION: while the create is parked inside Restore, the delete must
	// not have completed. (A delete that itself serializes the create — the
	// lock-order inversion — fails here as a timeout rather than a wrong final
	// state.)
	select {
	case err := <-deleteDone:
		t.Fatalf("DeleteSnapshot completed (%v) while a create was restoring the snapshot: "+
			"the delete removes the tree under a live Restore", err)
	case <-time.After(150 * time.Millisecond):
	}

	close(releaseRestore)
	if err := <-createDone; err != nil {
		t.Fatalf("the parked create failed: %v", err)
	}
	if err := <-deleteDone; err != nil {
		t.Fatalf("the waiting delete failed: %v", err)
	}

	// And the delete cleared the reference the create recorded, because it ran
	// AFTER it rather than beside it. A create that finished after
	// clearReferences had scanned would have left "snap-src" behind.
	sb, err := repo.Get("sb-racing")
	if err != nil {
		t.Fatalf("the created sandbox is not stored: %v", err)
	}
	if got := sb.CurrentSnapshotID(); got != "" {
		t.Fatalf("CurrentSnapshotID = %q on a sandbox whose source snapshot was deleted: the "+
			"create finished after clearReferences and wrote a dangling reference", got)
	}
	if h.snapshots.HasSnapshot(src.ID) {
		t.Fatal("the snapshot survived its delete")
	}
}

// TestCreateFromSnapshotObservesADeletionCleanly is the other direction: the
// delete already holds the snapshot lock (it is inside Delete, the tree removed
// but the registry not yet marked). A create that arrives must serialize behind
// it and then answer ErrSnapshotNotFound — no restore, no boot, no aggregate, and
// no sandbox directory left behind.
func TestCreateFromSnapshotObservesADeletionCleanly(t *testing.T) {
	h := newHarness()
	snap := h.seedSnapshot(t, Snapshot{ID: "snap-gone", Image: "alpine:3.20"})

	gotLock := make(chan struct{})
	releaseDelete := make(chan struct{})
	var once sync.Once
	blocking := h.blockingSnapshots()
	blocking.BeforeDelete = func(string) {
		once.Do(func() {
			close(gotLock)
			<-releaseDelete
		})
	}

	deleteDone := make(chan error, 1)
	go func() {
		_, err := h.newSnapshotter(h.repo).DeleteSnapshot(context.Background(), snap.ID)
		deleteDone <- err
	}()
	select {
	case <-gotLock:
	case <-time.After(5 * time.Second):
		t.Fatal("the delete never reached the store")
	}

	createDone := make(chan error, 1)
	go func() {
		cmd := createFromSnapshotCommand(snap.ID)
		cmd.ID = "sb-after-delete"
		_, err := NewCreateSandbox(h.deps()).CreateSandbox(context.Background(), cmd)
		createDone <- err
	}()

	// The create must be parked behind the delete's snapshot lock: it cannot
	// resolve a record the delete is in the middle of removing. (An inversion —
	// the delete taking the sandbox lock the create now holds — fails here as a
	// timeout.)
	select {
	case err := <-createDone:
		t.Fatalf("the create returned (%v) while the delete held the snapshot: it did not "+
			"serialize on the snapshot lock", err)
	case <-time.After(150 * time.Millisecond):
	}

	close(releaseDelete)
	if err := <-deleteDone; err != nil {
		t.Fatalf("delete: %v", err)
	}
	err := <-createDone
	if !errors.Is(err, ErrSnapshotNotFound) {
		t.Fatalf("create-from-a-deleted-snapshot = %v, want ErrSnapshotNotFound", err)
	}

	// Clean: no Restore, no boot, no aggregate, no leaked directory.
	if got := h.snapshots.Restores(); len(got) != 0 {
		t.Fatalf("Restore calls = %+v, want none: the deleted snapshot was restored", got)
	}
	if got := len(h.runtime.Specs()); got != 0 {
		t.Fatalf("boots = %d, want 0", got)
	}
	if _, err := h.repo.Get("sb-after-delete"); err == nil {
		t.Fatal("the refused create stored a sandbox")
	}
	if got := h.artifacts.DiscardedWritables(); len(got) != 0 {
		t.Fatalf("DiscardWritable calls = %v, want none: the refusal has no side effect to "+
			"compensate", got)
	}
}

// TestCreateFromSnapshotRecordsTheSourceAtomically: the sandbox a reader can see
// is stored WITH its snapshot reference and capture time, and the reference is
// never silently dropped (the old path ignored the setter's error).
func TestCreateFromSnapshotRecordsTheSourceAtomically(t *testing.T) {
	h := newHarness()
	snap := h.seedSnapshot(t, Snapshot{
		ID: "snap-src", Image: "alpine:3.20", CreatedAt: time.Unix(1700000000, 0).UTC(),
	})

	sb, err := h.uc.CreateSandbox(context.Background(), createFromSnapshotCommand(snap.ID))
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	stored, err := h.repo.Get(sb.ID())
	if err != nil {
		t.Fatalf("the created sandbox is not stored: %v", err)
	}
	if got := stored.CurrentSnapshotID(); got != snap.ID {
		t.Fatalf("stored CurrentSnapshotID = %q, want %q", got, snap.ID)
	}
	if got := stored.SnapshottedAt(); !got.Equal(snap.CreatedAt) {
		t.Fatalf("stored SnapshottedAt = %v, want the capture time %v", got, snap.CreatedAt)
	}
	if got := stored.State(); got != domain.StateReady {
		t.Fatalf("stored state = %v, want Ready", got)
	}
}
