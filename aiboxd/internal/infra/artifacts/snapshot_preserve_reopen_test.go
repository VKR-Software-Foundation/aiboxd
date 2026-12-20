package artifacts

import (
	"aiboxd/internal/contexts/sandbox"
	"context"
	"os"
	"path/filepath"
	"testing"
)

// This slice's white-box tests are split by BEHAVIOUR, not by source file: each
// file below is named for the behaviour it asserts.
// The snapshot, resolvconf, sweep and privileged-metadata tests drive the store
// through package-private constructors (newSnapshotTestStore, seedSnapshotTree,
// newStoreWithResolvers) and assert the exact tree and xattr state left behind.
// They are grouped by behaviour, not by source file.

// ==== from snapshot_test.go ====
// snapshotTestStore wires a store whose cp is EMULATED (regular files at the
// destination), so the layout assertions run on any filesystem: Preserve is a
// rename and DiscardWritable is one unlink, while Reopen is the only part that
// needs the cloner seam.
//
// The emulated cp is also the seam that proves Reopen goes through the Cloner: a
// Reopen that copied by hand would leave cpCalls at zero.

// Preserve renames the writable to a snapshot; Reopen reflinks it back; DiscardWritable unwinds only the clone.

// TestPreserveRenamesAndReplacesExistingSnapshot pins Preserve's whole
// filesystem contract:
//
//   - artifact.ext4 becomes snapshot.ext4 (the artifact.ext4 is GONE, because a
//     copy would leave a second writable behind for a create-failure cleanup to
//     find and delete),
//   - an existing snapshot.ext4 is REPLACED rather than kept beside the new one,
//   - the returned size is the preserved file's own size,
//   - a second sandbox is untouched: a Preserve that cleared the sandbox tree
//     would still pass every sb-1 assertion,
//   - a missing artifact.ext4 is an error, not a silent success.
func TestPreserveRenamesAndReplacesExistingSnapshot(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()

	artifactPath := h.seedWritable(t, "sb-1", "first generation")
	snapshotPath := filepath.Join(h.store.sandboxDir("sb-1"), "snapshot.ext4")
	if err := os.WriteFile(snapshotPath, []byte("older snapshot that must be replaced"), 0o644); err != nil {
		t.Fatal(err)
	}
	control := h.seedWritable(t, "sb-2", "bystander")

	size, err := h.store.Preserve(ctx, "sb-1")
	if err != nil {
		t.Fatalf("Preserve: %v", err)
	}
	if want := int64(len("first generation")); size != want {
		t.Errorf("Preserve returned %d bytes, want %d: the size must describe the preserved file",
			size, want)
	}
	if fileExists(t, artifactPath) {
		t.Errorf("%q still exists after Preserve: the writable must be renamed, not copied",
			artifactPath)
	}
	if got := readPreservedFile(t, snapshotPath); got != "first generation" {
		t.Errorf("snapshot.ext4 = %q, want the preserved generation %q: an existing snapshot must "+
			"be REPLACED", got, "first generation")
	}
	if got := readPreservedFile(t, control); got != "bystander" {
		t.Errorf("sb-2's writable = %q: Preserve of sb-1 touched another sandbox", got)
	}

	// Preserve sb-2 once, then again: the second Preserve has no artifact.ext4
	// and must refuse rather than report a snapshot it did not take.
	if _, err := h.store.Preserve(ctx, "sb-2"); err != nil {
		t.Fatalf("Preserve(sb-2) with an existing artifact: %v", err)
	}
	if _, err := h.store.Preserve(ctx, "sb-2"); err == nil {
		t.Fatal("Preserve with no artifact.ext4 = nil error, want a refusal")
	}
}

// TestReopenReflinksPreservedToWritable pins the resume half of the pair.
//
// Reopen must clone THROUGH the Cloner (cp --reflink=always <snapshot>
// <artifact>) and leave the snapshot untouched: it is the durable copy, and a
// resume that consumed it would make the second resume of the same snapshot a
// missing-file error.
func TestReopenReflinksPreservedToWritable(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()

	h.seedWritable(t, "sb-1", "preserved")
	if _, err := h.store.Preserve(ctx, "sb-1"); err != nil {
		t.Fatalf("Preserve: %v", err)
	}
	snapshotPath := filepath.Join(h.store.sandboxDir("sb-1"), "snapshot.ext4")
	artifactPath := filepath.Join(h.store.sandboxDir("sb-1"), "artifact.ext4")

	art := sandbox.Artifact{ImagePath: "/cache/alpine/rootfs.ext4"}
	got, err := h.store.Reopen(ctx, art, "sb-1")
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	if got.WritablePath != artifactPath {
		t.Fatalf("Reopen WritablePath = %q, want the sandbox's artifact.ext4 %q",
			got.WritablePath, artifactPath)
	}
	if len(h.cpCalls) != 1 {
		t.Fatalf("cp invocations = %d (%v), want exactly one reflink: Reopen must reuse the "+
			"Cloner seam", len(h.cpCalls), h.cpCalls)
	}
	argv := h.cpCalls[0]
	if len(argv) != 4 || argv[1] != "--reflink=always" || argv[2] != snapshotPath || argv[3] != artifactPath {
		t.Fatalf("cp argv = %q, want cp --reflink=always %s %s", argv, snapshotPath, artifactPath)
	}
	if !fileExists(t, snapshotPath) {
		t.Fatal("snapshot.ext4 is gone after Reopen: the preserved copy must not be consumed")
	}
	if !fileExists(t, artifactPath) {
		t.Fatalf("artifact.ext4 was not recreated at %q", artifactPath)
	}

	// Reopen of a sandbox with NO snapshot is a refusal: cloning a missing
	// source would surface as a VMM drive error naming nothing useful.
	if _, err := h.store.Reopen(ctx, art, "sb-no-snapshot"); err == nil {
		t.Fatal("Reopen with no snapshot.ext4 = nil error, want a refusal")
	}
}

// TestDiscardWritableLeavesPreserved: resume-failure cleanup removes the
// writable and NOT the preserved snapshot.
//
// This is the assertion that keeps DiscardWritable from being "Discard under a
// new name": a resume that fails midway must be able to unwind its fresh clone
// while leaving the disk that was going to be resumed in place.
func TestDiscardWritableLeavesPreserved(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()

	h.seedWritable(t, "sb-1", "preserved")
	if _, err := h.store.Preserve(ctx, "sb-1"); err != nil {
		t.Fatalf("Preserve: %v", err)
	}
	snapshotPath := filepath.Join(h.store.sandboxDir("sb-1"), "snapshot.ext4")
	artifactPath := filepath.Join(h.store.sandboxDir("sb-1"), "artifact.ext4")

	// A partial resume creates the writable and then fails before the guest is
	// provisioned.
	if _, err := h.store.Reopen(ctx, sandbox.Artifact{ImagePath: "/x/rootfs.ext4"}, "sb-1"); err != nil {
		t.Fatalf("Reopen: %v", err)
	}

	if err := h.store.DiscardWritable(ctx, "sb-1"); err != nil {
		t.Fatalf("DiscardWritable: %v", err)
	}
	if fileExists(t, artifactPath) {
		t.Errorf("%q survived DiscardWritable: the next Reopen would start from a half-written "+
			"clone", artifactPath)
	}
	if !fileExists(t, snapshotPath) {
		t.Fatalf("%q is gone after DiscardWritable: only the writable is transient; the "+
			"preserved snapshot is the disk being resumed", snapshotPath)
	}

	// Missing is success: the caller may unwind a resume that failed before
	// Reopen ran.
	if err := h.store.DiscardWritable(ctx, "sb-never-created"); err != nil {
		t.Fatalf("DiscardWritable of a sandbox with no writable = %v, want nil", err)
	}
	// And idempotent.
	if err := h.store.DiscardWritable(ctx, "sb-1"); err != nil {
		t.Fatalf("second DiscardWritable = %v, want nil", err)
	}
	if !fileExists(t, snapshotPath) {
		t.Fatal("snapshot.ext4 is gone after the second DiscardWritable")
	}
}
