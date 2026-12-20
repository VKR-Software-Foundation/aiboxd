package artifacts

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/layout"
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

// SweepTransient reclaims orphaned sandbox and snapshot trees while keeping images, live ids and each tree's own id alphabet apart.

// TestSweepTransientKeepsImagesAndLiveIDs is the startup reclaim.
//
// The store's safety property is that its trees are separate namespaces, and the
// sweep is the one operation that lists a tree and deletes what it does not
// recognize. It therefore must:
//
//   - keep a running sandbox's directory (its id is live),
//   - keep a PRESERVED sandbox's directory because its SANDBOX id is live — a
//     preserved disk lives at sandboxes/<id>/snapshot.ext4, and the sandbox
//     record is what names that state (the snapshot argument names the SEPARATE
//     snapshots/<id> tree and must not keep a sandbox directory),
//   - never remove an image, with or without live ids,
//   - count what it removed.
func TestSweepTransientKeepsImagesAndLiveIDs(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()

	imageDir := filepath.Join(h.store.imageRoot(), "alpine_3.20-0123456789abcdef")
	if err := os.MkdirAll(filepath.Join(imageDir, "rootfs"), 0o755); err != nil {
		t.Fatal(err)
	}
	imagePath := filepath.Join(imageDir, "rootfs.ext4")
	if err := os.WriteFile(imagePath, []byte("cache"), 0o644); err != nil {
		t.Fatal(err)
	}

	liveArtifact := h.seedWritable(t, "sb-live", "live")
	h.seedWritable(t, "sb-preserved", "preserved")
	if _, err := h.store.Preserve(ctx, "sb-preserved"); err != nil {
		t.Fatalf("Preserve: %v", err)
	}
	h.seedWritable(t, "sb-orphan", "orphan")

	kept := []string{
		imagePath,
		liveArtifact,
		filepath.Join(h.store.sandboxDir("sb-preserved"), "snapshot.ext4"),
	}

	removed, err := h.store.SweepTransient(ctx, []string{"sb-live", "sb-preserved"}, nil)
	if err != nil {
		t.Fatalf("SweepTransient: %v", err)
	}
	if removed != 1 {
		t.Errorf("SweepTransient removed %d entries, want 1 (sb-orphan's writable only)", removed)
	}
	for _, p := range kept {
		if !fileExists(t, p) {
			t.Errorf("%q was removed by the sweep: only entries no live id owns may be removed", p)
		}
	}
	if fileExists(t, h.store.sandboxDir("sb-orphan")) {
		t.Errorf("%q survived the sweep: an orphaned writable leaks its disk for the life of "+
			"the deployment", h.store.sandboxDir("sb-orphan"))
	}

	// With NO live ids, everything transient goes — and the image stays. It is
	// the assertion that keeps the sweep from being an image cleaner once the
	// caller passes empty sets.
	removed, err = h.store.SweepTransient(ctx, nil, nil)
	if err != nil {
		t.Fatalf("SweepTransient(nil, nil): %v", err)
	}
	if removed != 2 {
		t.Errorf("SweepTransient(nil, nil) removed %d entries, want 2 (sb-live and sb-preserved's "+
			"snapshot)", removed)
	}
	if fileExists(t, h.store.sandboxDir("sb-live")) || fileExists(t, h.store.sandboxDir("sb-preserved")) {
		t.Error("a sandbox directory with no live id survived the sweep")
	}
	if !fileExists(t, imagePath) {
		t.Fatal("the sweep removed a cached image with no live id: images are never transient")
	}
}

// ==== from snapshotstore_test.go ====
// The SnapshotStore is the EXPLICIT snapshot half of the artifact port: a
// preserved sandbox disk becomes an immutable snapshot the deployment retains,
// restores again and again, and deletes on request. These tests pin the three
// filesystem rules the design states:
//
//  1. Create reflinks through the Cloner and writes meta.json only AFTER the
//     rootfs is complete, so a reader never sees a manifest for a disk that is
//     still being copied.
//  2. A failed Create leaves NO snapshot directory behind: a half-copied rootfs
//     would be a snapshot a client could name and a restore would boot.
//  3. Restore reflinks the snapshot to a sandbox writable and NEVER consumes or
//     mutates the snapshot.

// TestSweepTransientKeepsTheIdSpacesApart is the keep-set defect: a name in one
// set must not protect the OTHER tree's entry of the same name.
func TestSweepTransientKeepsTheIdSpacesApart(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()

	// One name live as a SANDBOX, one live as a SNAPSHOT, each present in BOTH
	// trees. Only the tree its own id space names may keep it.
	shared := "sb-7f3a2c"
	sandboxLive := h.seedWritable(t, shared, "live sandbox")
	h.seedSnapshotTree(t, shared, "a snapshot id equal to a sandbox id")

	snapshotOnly := "snap-1"
	snapshotTreeKeep := h.seedSnapshotTree(t, snapshotOnly, "live snapshot")
	h.seedWritable(t, snapshotOnly, "a sandbox id equal to a snapshot id")

	removed, err := h.store.SweepTransient(ctx, []string{shared}, []string{snapshotOnly})
	if err != nil {
		t.Fatalf("SweepTransient: %v", err)
	}
	// Two entries go: the snapshot-directory copy of the sandbox name, and the
	// sandbox-directory copy of the snapshot name.
	if removed != 2 {
		t.Fatalf("SweepTransient removed %d entries, want 2 (each tree's foreign name): the keep "+
			"sets were conflated", removed)
	}
	if !fileExists(t, sandboxLive) {
		t.Errorf("%q was removed: %q is a LIVE sandbox id", sandboxLive, shared)
	}
	if fileExists(t, filepath.Join(h.store.snapshotDir(shared), "rootfs.ext4")) {
		t.Errorf("snapshots/%s survived because %q is a live SANDBOX id: a snapshot keep set does "+
			"not name sandboxes", shared, shared)
	}
	if !fileExists(t, snapshotTreeKeep) {
		t.Errorf("%q was removed: %q is a LIVE snapshot id", snapshotTreeKeep, snapshotOnly)
	}
	if fileExists(t, h.store.sandboxDir(snapshotOnly)) {
		t.Errorf("sandboxes/%s survived because %q is a live SNAPSHOT id", snapshotOnly, snapshotOnly)
	}
}

// TestSweepTransientValidatesEachTreeWithItsOwnRule: the snapshot tree accepts the
// ids a snapshot generator mints, which include '_' — the sandbox alphabet does
// not. A sweep that validated the snapshot tree with the sandbox rule reported an
// error (and stopped) on an id it should simply have removed, or — had the keep
// set named it — refused an entry it had just decided was live.
func TestSweepTransientValidatesEachTreeWithItsOwnRule(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()

	// An underscore id, DEAD in both trees: the sweep must remove it from the
	// snapshot tree. With the sandbox validator it reported
	// `snapshot_1 contains '_'` instead, which is a rule the snapshot tree does
	// not have.
	dead := "snapshot_1"
	if err := os.MkdirAll(h.store.snapshotDir(dead), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(h.store.sandboxDir(dead), 0o755); err != nil {
		t.Fatal(err)
	}

	removed, err := h.store.SweepTransient(ctx, nil, nil)
	if err != nil {
		t.Fatalf("SweepTransient over a snapshot id containing '_': %v — the snapshot tree was "+
			"validated with the sandbox alphabet", err)
	}
	if removed != 2 {
		t.Fatalf("removed %d entries, want 2", removed)
	}

	// The LIVE underscore snapshot is kept, unchanged.
	keep := "snapshot_keep"
	h.seedSnapshotTree(t, keep, "content")
	if _, err := h.store.SweepTransient(ctx, nil, []string{keep}); err != nil {
		t.Fatalf("SweepTransient keeping %q: %v", keep, err)
	}
	if !fileExists(t, filepath.Join(h.store.snapshotDir(keep), "rootfs.ext4")) {
		t.Fatalf("%q was removed although it is live", keep)
	}
}

// TestSweepTransientRefusesAForgedNameInEitherTree: the validators still guard the
// joined path. A name the tree's own rule rejects is refused with an error naming
// it, and the sweep stops rather than deleting something it could not check.
//
// The snapshot tree is where the rule MATTERS: its alphabet is wider (it allows
// '_' and everything the sandbox rule allows), so a forged name there is the one a
// sweep validated with the sandbox rule would have waved through.
func TestSweepTransientRefusesAForgedNameInEitherTree(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		tree string
		name string
	}{
		{layout.SnapshotTreeName, "snap one"},
		{layout.SnapshotTreeName, "snap:one"},
		{layout.SnapshotTreeName, "snap\tone"},
	} {
		h := newSnapshotTestStore(t)
		h.seedRawEntry(t, tc.tree, tc.name)
		n, err := h.store.SweepTransient(ctx, nil, nil)
		if err == nil {
			t.Errorf("SweepTransient with a forged entry %q under %s = nil error (removed %d), "+
				"want a refusal", tc.name, tc.tree, n)
		}
	}

	// A name that needs no filesystem entry to demonstrate: ".." cannot exist as
	// a directory (the kernel refuses it), so the rule is asserted directly on
	// both validators, and "../x" on the sandbox one — the tree whose entries are
	// joined under a client-chosen id.
	for _, name := range []string{"..", "../x", "a/b", `a\b`} {
		if err := layout.ValidateSandboxDirName(name); err == nil {
			t.Errorf("ValidateSandboxDirName(%q) = nil, want a refusal", name)
		}
	}
	for _, name := range []string{"..", "../x", "a/b"} {
		if err := layout.ValidateSnapshotDirName(name); err == nil {
			t.Errorf("ValidateSnapshotDirName(%q) = nil, want a refusal", name)
		}
	}
}

// ==== from privileged_metadata_test.go ====
// ---------------------------------------------------------------------------
// Privileged metadata in a hostile layer
//
// archive.Apply runs with containerd/v2@v2.1.4's defaults, and WithNoSameOwner
// is NOT one of them, so a layer decides privileged metadata for files inside
// the artifact. Verified against the vendored source:
//
//   - uid/gid: os.Lchown to hdr.Uid/hdr.Gid (tar.go:396-403), unconditional
//     because NoSameOwner defaults false (tar_opts.go:31,68-73).
//   - setuid/setgid: lchmod(path, hdrInfo.Mode()) AFTER the chown (tar.go:428),
//     so a 04755 entry keeps S_ISUID on disk.
//   - security.capability: PAX "SCHILY.xattr." records are handed to setxattr
//     (tar.go:406-425); only the "trusted." prefix is refused
//     (tar_unix.go:135-141), so security.* passes.
//   - device nodes: mknod'd whenever the host is not in a user namespace
//     (tar_unix.go:99-125), which is how production runs (containerSpec in
//     payload_spec.go names only mount/ipc/uts).
//
// The container has no user namespace, so a setuid-root file in the artifact
// gives a real euid 0 in the guest: inode uid 0 IS the guest kernel's root. The
// artifact is also CACHED at <Root>/images and cloned per sandbox
// (artifacts.go:521, :672-688), so one poisoned layer would serve every sandbox
// built from that ref. That is why the assertions below are made on the CACHED
// tree, not on a staging directory that might be sanitised after publication.
// ---------------------------------------------------------------------------
