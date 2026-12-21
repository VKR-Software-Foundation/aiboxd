package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/proc"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestRemoveJailTreeFailsOnPermissionDeniedRemoval pins that a jail tree that
// could not be removed is an error, never reported as success.
func TestRemoveJailTreeFailsOnPermissionDeniedRemoval(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can remove a directory regardless of its permission bits")
	}
	root := t.TempDir()
	jail := filepath.Join(root, "sb-1", "root")
	locked := filepath.Join(jail, "locked")
	if err := os.MkdirAll(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(locked, "child"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	err := proc.RemoveJailTree(filepath.Join(root, "sb-1"))
	if err == nil {
		t.Fatal("RemoveJailTree = nil on a tree it could not remove")
	}
	if !errors.Is(err, os.ErrPermission) {
		t.Errorf("RemoveJailTree error = %v, want it to wrap os.ErrPermission", err)
	}
}

// TestLogTailReadsOnlyTheTailOfALargeFile pins both the exact output and the
// bounded read: reading a 16 MiB log must not allocate the whole file just to
// quote its last 40 lines.
func TestLogTailReadsOnlyTheTailOfALargeFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large.log")
	const size = 16 << 20
	var tail strings.Builder
	for i := 0; i < 45; i++ {
		fmt.Fprintf(&tail, "tail line %d\n", i)
	}
	tailBytes := []byte(tail.String())

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(size); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if _, err := f.WriteAt(tailBytes, size-int64(len(tailBytes))); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got := proc.LogTail(path)
	runtime.ReadMemStats(&after)

	var wantLines []string
	for i := 5; i < 45; i++ {
		wantLines = append(wantLines, fmt.Sprintf("tail line %d", i))
	}
	want := fmt.Sprintf("%s (last %d lines):\n%s", path, len(wantLines), strings.Join(wantLines, "\n"))
	if got != want {
		t.Fatalf("LogTail() = %q, want %q", got, want)
	}

	// The old whole-file read allocates at least the 16 MiB file (and usually a
	// second copy as a string). A bounded backward read allocates a few KiB.
	const allocBudget = 4 << 20
	if delta := after.TotalAlloc - before.TotalAlloc; delta > allocBudget {
		t.Fatalf("LogTail allocated %d bytes for a %d-byte file, want <= %d: it read the whole file",
			delta, size, allocBudget)
	}
}

// TestLogTailTrimsTrailingNewlinesAndBoundsLines pins the small-file contract
// the bounded implementation must preserve: trailing newlines are trimmed and
// at most config.LogTailLines lines are returned.
func TestLogTailTrimsTrailingNewlinesAndBoundsLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "small.log")
	if err := os.WriteFile(path, []byte("one\ntwo\n\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := proc.LogTail(path)
	want := fmt.Sprintf("%s (last 2 lines):\none\ntwo", path)
	if got != want {
		t.Fatalf("LogTail() = %q, want %q", got, want)
	}
	if got := proc.LogTail(filepath.Join(t.TempDir(), "missing.log")); got != "" {
		t.Fatalf("LogTail(missing) = %q, want empty", got)
	}
}
