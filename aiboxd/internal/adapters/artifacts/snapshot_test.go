package artifacts

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"aiboxd/internal/ports"
)

// snapshotTestStore wires a store whose cp is EMULATED (regular files at the
// destination), so the layout assertions run on any filesystem: Preserve is a
// rename and DiscardWritable is one unlink, while Reopen is the only part that
// needs the cloner seam.
//
// The emulated cp is also the seam that proves Reopen goes through the Cloner: a
// Reopen that copied by hand would leave cpCalls at zero.
type snapshotTestStore struct {
	store *Store
	// cpCalls records each cp argv, so the reflink claim is asserted rather
	// than inferred from a file's existence.
	cpCalls [][]string
}

func newSnapshotTestStore(t *testing.T) *snapshotTestStore {
	t.Helper()
	h := &snapshotTestStore{}
	store, err := New(Config{
		Root:            reflinkTempDir(t),
		KernelPath:      testKernelPath,
		GuestRootFSPath: testGuestRootFSPath,
		Source:          newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig())),
		Run: func(_ context.Context, name string, args ...string) error {
			if name != "cp" {
				return nil // mkfs is not under test
			}
			h.cpCalls = append(h.cpCalls, append([]string{name}, args...))
			dst := args[len(args)-1]
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			return os.WriteFile(dst, []byte("clone"), 0o644)
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h.store = store
	return h
}

// seedWritable writes a sandbox's artifact.ext4 and returns its path.
func (h *snapshotTestStore) seedWritable(t *testing.T, sandboxID, content string) string {
	t.Helper()
	p := filepath.Join(h.store.sandboxDir(sandboxID), "artifact.ext4")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("seed %s: %v", p, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("seed %s: %v", p, err)
	}
	return p
}

func fileExists(t *testing.T, p string) bool {
	t.Helper()
	_, err := os.Stat(p)
	if err == nil {
		return true
	}
	if !os.IsNotExist(err) {
		t.Fatalf("stat %s: %v", p, err)
	}
	return false
}

func readPreservedFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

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

	art := ports.Artifact{ImagePath: "/cache/alpine/rootfs.ext4"}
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
	if _, err := h.store.Reopen(ctx, ports.Artifact{ImagePath: "/x/rootfs.ext4"}, "sb-1"); err != nil {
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

// TestSnapshotDirNameRefusesEscapingIDs: validateSnapshotDirName is what every
// snapshot-subtree path is built through, so it has to refuse the names that
// would make a joined path name something other than one snapshot.
//
// "." and ".." are the destructive pair — a snapshot directory of ".." resolves
// to the tree root, and removing it wholesale would take every snapshot with it —
// and a separator escapes the subtree entirely. The accepted control proves the
// validator is not refusing everything.
func TestSnapshotDirNameRefusesEscapingIDs(t *testing.T) {
	store, err := New(Config{
		Root:            reflinkTempDir(t),
		KernelPath:      testKernelPath,
		GuestRootFSPath: testGuestRootFSPath,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	for _, id := range []string{"", ".", "..", "a/b", `a\b`, "snap one", "snap\x00x"} {
		if _, err := store.snapshotPath(id); err == nil {
			t.Errorf("snapshotPath(%q) = nil error, want a refusal", id)
		}
	}
	// The generator's own output must pass: the validator cannot be so strict
	// that the ids this store is handed are unusable.
	for _, id := range []string{"snap-1", "sb-a7f3c2", "snapshot_2.1"} {
		got, err := store.snapshotPath(id)
		if err != nil {
			t.Errorf("snapshotPath(%q) = %v, want the named snapshot", id, err)
			continue
		}
		if want := filepath.Join(store.root, snapshotTreeName, id); got != want {
			t.Errorf("snapshotPath(%q) = %q, want %q", id, got, want)
		}
	}
}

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
