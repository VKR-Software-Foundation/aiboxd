package tests

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSnapshotStoreCreateLeavesNoTempAndMetaReadable pins the observable half
// of the meta.json durability contract: Create stages the manifest in the
// snapshot's own directory, renames it into place, and leaves no *.tmp* file
// behind; the published meta.json is readable byte-for-byte afterwards.
func TestSnapshotStoreCreateLeavesNoTempAndMetaReadable(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()
	h.seedPreserved(t, "sb-1", "sandbox one disk")
	h.setRun(t, copyRun(t))

	meta := []byte(`{"id":"snap-1","status":"created","sizeBytes":16}`)
	size, err := h.store.Create(ctx, "snap-1", "sb-1", meta)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if want := int64(len("sandbox one disk")); size != want {
		t.Errorf("Create size = %d, want %d", size, want)
	}

	dir := h.snapshotDir("snap-1")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read snapshot dir %s: %v", dir, err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
		if strings.Contains(e.Name(), ".tmp") {
			t.Errorf("snapshot dir contains leftover temp file %q after Create (entries %v)", e.Name(), names)
		}
	}
	if got := readPreservedFile(t, filepath.Join(dir, "meta.json")); got != string(meta) {
		t.Errorf("meta.json = %q, want %q", got, meta)
	}
	// Exactly the two files Create promises: the reflinked rootfs and meta.json.
	if len(names) != 2 {
		t.Errorf("snapshot dir entries = %v, want exactly [meta.json rootfs.ext4]", names)
	}

	// A meta.json that cannot be published (here a non-empty directory at the
	// destination path) fails Create and leaves no snapshot directory, temp
	// file included.
	snap2Dir := h.snapshotDir("snap-2")
	blocker := filepath.Join(snap2Dir, "meta.json")
	if err := os.MkdirAll(blocker, 0o755); err != nil {
		t.Fatalf("seed %s: %v", blocker, err)
	}
	if err := os.WriteFile(filepath.Join(blocker, "blocker"), []byte("x"), 0o644); err != nil {
		t.Fatalf("seed %s/blocker: %v", blocker, err)
	}
	if _, err := h.store.Create(ctx, "snap-2", "sb-1", meta); err == nil {
		t.Fatal("Create with an unpublishable meta.json = nil error, want a failure")
	}
	if fileExists(t, snap2Dir) {
		t.Errorf("%q survived a failed meta publish: the temp file and rootfs must be removed with it", snap2Dir)
	}
}
