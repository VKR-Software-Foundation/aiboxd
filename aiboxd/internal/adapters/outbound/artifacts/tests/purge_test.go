package tests

import (
	"context"
	"testing"
)

// TestPurgeRemovesTheWholeSandboxDirectoryIncludingThePreservedDisk pins the
// difference between Purge and DiscardWritable: Purge is the delete-sandbox verb
// and MUST remove the preserved snapshot.ext4 too, because the sandbox that owned
// it is going away.
func TestPurgeRemovesTheWholeSandboxDirectoryIncludingThePreservedDisk(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()
	h.seedWritable(t, "sb-1", "writable")
	preserved := h.seedPreserved(t, "sb-1", "preserved disk")

	if err := h.store.Purge(ctx, "sb-1"); err != nil {
		t.Fatalf("Purge: %v", err)
	}
	if fileExists(t, preserved) {
		t.Fatalf("preserved disk %s survived Purge", preserved)
	}
	if fileExists(t, h.sandboxDir("sb-1")) {
		t.Fatalf("sandbox directory %s survived Purge", h.sandboxDir("sb-1"))
	}
}

// TestPurgeLeavesOtherSandboxesAndSnapshotsUntouched guards the blast radius: a
// delete of one sandbox must not reach another sandbox's disk or the explicit
// snapshot tree.
func TestPurgeLeavesOtherSandboxesAndSnapshotsUntouched(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()
	h.seedWritable(t, "sb-1", "one")
	otherWritable := h.seedWritable(t, "sb-2", "two")
	otherPreserved := h.seedPreserved(t, "sb-2", "two preserved")
	snapRootfs := h.seedSnapshotTree(t, "snap-1", "snapshot")

	if err := h.store.Purge(ctx, "sb-1"); err != nil {
		t.Fatalf("Purge: %v", err)
	}
	if !fileExists(t, otherWritable) || !fileExists(t, otherPreserved) || !fileExists(t, snapRootfs) {
		t.Fatalf("Purge(sb-1) removed unrelated state: sb-2 writable=%v preserved=%v snap-1=%v",
			fileExists(t, otherWritable), fileExists(t, otherPreserved), fileExists(t, snapRootfs))
	}
}

// TestPurgeIsSafeWhenNothingWasCreated: a delete may name a sandbox that never
// reached Writable (a create that failed before minting one), so a missing
// directory is success.
func TestPurgeIsSafeWhenNothingWasCreated(t *testing.T) {
	h := newSnapshotTestStore(t)
	if err := h.store.Purge(context.Background(), "sb-absent"); err != nil {
		t.Fatalf("Purge(absent) = %v, want nil", err)
	}
}

// TestPurgeRejectsAnUnusableSandboxName: the id becomes a path component, so an
// invalid one must be refused rather than traversed.
func TestPurgeRejectsAnUnusableSandboxName(t *testing.T) {
	h := newSnapshotTestStore(t)
	if err := h.store.Purge(context.Background(), "../escape"); err == nil {
		t.Fatal("Purge(../escape) = nil, want a validation error")
	}
}
