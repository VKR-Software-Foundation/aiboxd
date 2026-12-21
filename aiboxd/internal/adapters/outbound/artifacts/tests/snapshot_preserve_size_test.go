package tests

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestPreserveReportsSizeWithoutPostRenameStat pins that Preserve returns the
// size observed before the atomic rename and does not fail on a stat AFTER the
// rename has already preserved the disk.
//
// The writable is a symlink to the existing preserved file: os.Stat follows it
// before the rename (size known), then the rename replaces snapshot.ext4 with
// the symlink itself, so a post-rename os.Stat(dst) follows a self-referential
// link and fails ELOOP. The rename succeeded, so Preserve must still report the
// pre-rename size instead of turning the preserved disk into an error.
func TestPreserveReportsSizeWithoutPostRenameStat(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()

	snapshotPath := filepath.Join(h.sandboxDir("sb-1"), "snapshot.ext4")
	if err := os.MkdirAll(filepath.Dir(snapshotPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const prior = "prior preserved disk"
	if err := os.WriteFile(snapshotPath, []byte(prior), 0o644); err != nil {
		t.Fatal(err)
	}
	artifactPath := filepath.Join(h.sandboxDir("sb-1"), "artifact.ext4")
	if err := os.Symlink("snapshot.ext4", artifactPath); err != nil {
		t.Fatal(err)
	}

	size, err := h.store.Preserve(ctx, "sb-1")
	if err != nil {
		t.Fatalf("Preserve = %v after a successful rename; the post-rename stat must not fail the preserve", err)
	}
	if want := int64(len(prior)); size != want {
		t.Errorf("Preserve returned %d bytes, want the pre-rename stat size %d", size, want)
	}
	if _, err := os.Lstat(artifactPath); !os.IsNotExist(err) {
		t.Errorf("artifact.ext4 lstat err = %v, want it gone after the rename", err)
	}
}
