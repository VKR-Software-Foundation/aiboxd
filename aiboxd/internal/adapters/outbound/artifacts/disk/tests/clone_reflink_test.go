package tests

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/disk"
	"aiboxd/internal/adapters/outbound/artifacts/runner"
	"aiboxd/internal/adapters/outbound/artifacts/testkit"
)

// A sandbox writable is a cp --reflink=always clone; a filesystem that cannot reflink is a named error, never a silent copy.

func TestCloneUsesReflink(t *testing.T) {
	root, err := testkit.ReflinkTempDir()
	if err != nil {
		t.Fatalf("reflink temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	if err := testkit.RequireReflink(root); err != nil {
		t.Skip(err)
	}

	var mu sync.Mutex
	var argv [][]string
	c := disk.NewCloner(func(_ context.Context, name string, args ...string) error {
		mu.Lock()
		defer mu.Unlock()
		argv = append(argv, append([]string{name}, args...))
		return nil
	})

	src := filepath.Join(root, "base.ext4")
	if err := os.WriteFile(src, make([]byte, 64<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(root, "clone.ext4")

	if err := c.Clone(context.Background(), src, dst); err != nil {
		t.Fatalf("clone: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(argv) != 1 {
		t.Fatalf("cp invocations = %d, want 1", len(argv))
	}
	want := []string{"cp", "--reflink=always", src, dst}
	if !testkit.EqualStrings(argv[0], want) {
		t.Errorf("cp argv = %q, want %q: --reflink=always must be passed", argv[0], want)
	}
}

// TestCloneSurfacesNonReflinkFilesystemAsNamedError drives the failure path: cp
// reports the kernel's "Operation not supported" and the clone must surface
// ErrReflinkUnsupported rather than quietly copying the artifact.
func TestCloneSurfacesNonReflinkFilesystemAsNamedError(t *testing.T) {
	root, err := testkit.ReflinkTempDir()
	if err != nil {
		t.Fatalf("reflink temp dir: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	c := disk.NewCloner(func(_ context.Context, name string, args ...string) error {
		return &runner.CommandError{
			Name:   name,
			Args:   args,
			Stderr: "cp: failed to clone '" + args[len(args)-1] + "': Operation not supported",
			Err:    testkit.ErrFakeExit1,
		}
	})

	src := filepath.Join(root, "base.ext4")
	if err := os.WriteFile(src, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(root, "clone.ext4")

	err = c.Clone(context.Background(), src, dst)
	if !errors.Is(err, disk.ErrReflinkUnsupported) {
		t.Fatalf("clone on a non-reflink filesystem = %v, want ErrReflinkUnsupported "+
			"(a reflink-capable filesystem is required; a silent full copy is not acceptable)", err)
	}
	if _, statErr := os.Stat(dst); statErr == nil {
		t.Error("a file exists at the destination after a failed reflink: a fallback copy was written")
	}
}
