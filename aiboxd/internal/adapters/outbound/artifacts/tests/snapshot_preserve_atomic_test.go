package tests

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestPreserveRenameFailureKeepsExistingSnapshot: Preserve must replace an
// existing snapshot.ext4 with the rename itself, not by unlinking it first.
//
// The writable here is a directory, so renaming it over the existing regular
// file fails (ENOTDIR). The old unlink-then-rename sequence would remove the
// prior snapshot and then move the directory into its place; a direct rename
// fails and leaves the prior preserved disk intact.
func TestPreserveRenameFailureKeepsExistingSnapshot(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()

	snapshotPath := filepath.Join(h.sandboxDir("sb-1"), "snapshot.ext4")
	if err := os.MkdirAll(filepath.Dir(snapshotPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapshotPath, []byte("prior preserved disk"), 0o644); err != nil {
		t.Fatal(err)
	}

	artifactPath := filepath.Join(h.sandboxDir("sb-1"), "artifact.ext4")
	if err := os.Mkdir(artifactPath, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := h.store.Preserve(ctx, "sb-1"); err == nil {
		t.Fatal("Preserve with a failing rename = nil error, want a refusal")
	}
	if got := readPreservedFile(t, snapshotPath); got != "prior preserved disk" {
		t.Fatalf("snapshot.ext4 = %q after a failed Preserve, want the prior preserved disk "+
			"intact: the old snapshot must not be removed before the rename", got)
	}
	if _, err := os.Lstat(artifactPath); err != nil {
		t.Fatalf("artifact.ext4 is gone after a failed Preserve: %v", err)
	}
}
