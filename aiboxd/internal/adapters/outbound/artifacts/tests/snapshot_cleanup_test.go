package tests

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/layout"
)

// TestSnapshotCreateJoinsCleanupFailureOnStatError pins that Create's failure
// path does not swallow os.RemoveAll's error: when sizing the reflinked rootfs
// fails and the partial snapshot directory cannot be removed, both failures
// are reported.
func TestSnapshotCreateJoinsCleanupFailureOnStatError(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()
	h.seedPreserved(t, "sb-1", "disk")
	snapRoot := layout.SnapshotRoot(h.root)
	t.Cleanup(func() { _ = os.Chmod(snapRoot, 0o755) })

	h.setRun(t, func(_ context.Context, name string, args ...string) error {
		if name != "cp" {
			return nil
		}
		dst := args[len(args)-1]
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		// A dangling symlink makes Create's post-clone os.Stat(dst) fail.
		if err := os.Symlink(filepath.Join(filepath.Dir(dst), "missing-rootfs"), dst); err != nil {
			return err
		}
		// Make the snapshot tree unwritable so os.RemoveAll(dir) cannot remove
		// the snapshot directory, forcing cleanup to report an error too.
		return os.Chmod(snapRoot, 0o555)
	})

	_, err := h.store.Create(ctx, "snap-cleanup", "sb-1", []byte(`{}`))
	if err == nil {
		t.Fatal("Create with a dangling rootfs = nil error, want the stat failure")
	}
	if !strings.Contains(err.Error(), "size the snapshot rootfs") {
		t.Errorf("Create error = %v, want it to name the stat failure", err)
	}
	if !strings.Contains(err.Error(), "remove partial snapshot") {
		t.Errorf("Create error = %v, want it to include the cleanup failure", err)
	}
}
