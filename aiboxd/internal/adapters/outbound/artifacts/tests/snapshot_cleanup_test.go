package tests

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/disk"
	"aiboxd/internal/adapters/outbound/artifacts/snapshots"
)

// TestSnapshotCreateJoinsCleanupFailureOnStatError pins that Create's failure
// path does not swallow the cleanup error: when sizing the reflinked rootfs
// fails and the partial snapshot directory cannot be removed, both failures
// are reported.
func TestSnapshotCreateJoinsCleanupFailureOnStatError(t *testing.T) {
	h := newSnapshotTestStore(t)
	ctx := context.Background()
	h.seedPreserved(t, "sb-1", "disk")

	run := func(_ context.Context, name string, args ...string) error {
		if name != "cp" {
			return nil
		}
		dst := args[len(args)-1]
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		// A dangling symlink makes Create's post-clone os.Stat(dst) fail.
		return os.Symlink(filepath.Join(filepath.Dir(dst), "missing-rootfs"), dst)
	}
	cleanupErr := errors.New("injected cleanup refusal")
	_, err := snapshots.CreateWithCleanup(ctx, h.root, disk.NewCloner(run), "snap-cleanup", "sb-1", []byte(`{}`),
		func(string) error { return cleanupErr })
	if err == nil {
		t.Fatal("Create with a dangling rootfs = nil error, want the stat failure")
	}
	if !strings.Contains(err.Error(), "size the snapshot rootfs") {
		t.Errorf("Create error = %v, want it to name the stat failure", err)
	}
	if !strings.Contains(err.Error(), "remove partial snapshot") {
		t.Errorf("Create error = %v, want it to include the cleanup failure", err)
	}
	if !errors.Is(err, cleanupErr) {
		t.Errorf("Create error = %v, want the injected cleanup error joined in", err)
	}
	if !fileExists(t, h.snapshotDir("snap-cleanup")) {
		t.Error("the partial snapshot directory was removed even though cleanup reported an error")
	}
}
