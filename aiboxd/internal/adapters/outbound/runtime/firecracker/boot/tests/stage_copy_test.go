package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/boot/stage"
	"os"
	"path/filepath"
	"testing"
)

// TestStageOneDoesNotMutateTheSourceMode pins that staging a jail copy never
// changes the host artifact it was copied from.
//
// A hard link shares the inode, so the chmod StageOne applies to the jail copy
// also rewrites the source's mode (and a later chown would rewrite its owner).
// The jail copy must be a separate file.
func TestStageOneDoesNotMutateTheSourceMode(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "kernel")
	if err := os.WriteFile(src, []byte("kernel-bytes"), 0o600); err != nil {
		t.Fatalf("write source: %v", err)
	}
	if err := os.Chmod(src, 0o600); err != nil {
		t.Fatalf("chmod source: %v", err)
	}
	dst := filepath.Join(dir, "jail", "vmlinux")
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatalf("mkdir jail: %v", err)
	}

	if err := stage.StageOne(src, dst, 0o444); err != nil {
		t.Fatalf("StageOne: %v", err)
	}

	sfi, err := os.Stat(src)
	if err != nil {
		t.Fatalf("stat source: %v", err)
	}
	if got := sfi.Mode().Perm(); got != 0o600 {
		t.Errorf("source mode after staging = %o, want 0600: the jail chmod must not alter the host artifact", got)
	}
	dfi, err := os.Stat(dst)
	if err != nil {
		t.Fatalf("stat staged copy: %v", err)
	}
	if got := dfi.Mode().Perm(); got != 0o444 {
		t.Errorf("staged copy mode = %o, want 0444", got)
	}
	if os.SameFile(sfi, dfi) {
		t.Error("staged copy is the same inode as the source; staging must copy, not hard-link")
	}
}
