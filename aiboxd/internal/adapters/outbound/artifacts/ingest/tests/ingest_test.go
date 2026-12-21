package tests

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/ingest"
	"aiboxd/internal/adapters/outbound/artifacts/runner"
	"aiboxd/internal/adapters/outbound/artifacts/testkit"
)

// These are the LEAF-level tests for ingest: what Pack does to the target file
// and what counts as a "filesystem too small" failure. The behaviour tests that
// drive a whole Build through the facade (resolv.conf in the tree, sanitising,
// the default working directory, layer order) live in the root package beside
// *Store.Materialize, because they exercise the facade and a subpackage cannot
// import its parent.
//
// The names here are distinct from the root suite on purpose: a test name must
// say what THIS package proves, and a second `TestIngestProducesARawExt4Image`
// beside the facade's would be two tests claiming one name.

// TestPackProducesARawExt4Image pins the mkfs argv and the raw-filesystem
// shape: ext4 magic, no MBR, at the default start size.
func TestPackProducesARawExt4Image(t *testing.T) {
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, "hello.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), ingest.ArtifactFileName)

	var argv [][]string
	if err := ingest.Pack(context.Background(), tree, out, func(_ context.Context, name string, args ...string) error {
		argv = append(argv, append([]string{name}, args...))
		return nil
	}, 0, 0); err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if len(argv) != 1 {
		t.Fatalf("mkfs invocations = %d, want 1", len(argv))
	}
	want := []string{"mkfs.ext4", "-t", "ext4", "-d", tree, "-F", "-q", "-m", "0", out}
	if !testkit.EqualStrings(argv[0], want) {
		t.Errorf("mkfs argv = %q, want %q", argv[0], want)
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatalf("stat %q: %v", out, err)
	}
	if info.Size() != ingest.DefaultSizeBytes {
		t.Errorf("packed file = %d bytes, want the default start size %d", info.Size(), ingest.DefaultSizeBytes)
	}
}

// TestPackGrowsOnSpaceFailure: an ENOSPC-shaped mkfs failure doubles the target
// and retries, and stops at the cap.
func TestPackGrowsOnSpaceFailure(t *testing.T) {
	out := filepath.Join(t.TempDir(), ingest.ArtifactFileName)
	var sizes []int64
	calls := 0
	err := ingest.Pack(context.Background(), t.TempDir(), out, func(_ context.Context, name string, args ...string) error {
		calls++
		info, serr := os.Stat(args[len(args)-1])
		if serr == nil {
			sizes = append(sizes, info.Size())
		}
		if calls < 3 {
			return &runner.CommandError{Name: name, Stderr: "could not allocate block in ext2 filesystem", Err: testkit.ErrFakeExit1}
		}
		return nil
	}, 1024, 4096)
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	if len(sizes) != 3 {
		t.Fatalf("mkfs attempts = %d, want 3", len(sizes))
	}
	if sizes[0] != 1024 || sizes[1] != 2048 || sizes[2] != 4096 {
		t.Errorf("sizes tried = %v, want [1024 2048 4096]", sizes)
	}
}

// TestPackStopsAtTheCap: a size failure that keeps happening must not double
// forever. It returns the capped error rather than looping.
func TestPackStopsAtTheCap(t *testing.T) {
	out := filepath.Join(t.TempDir(), ingest.ArtifactFileName)
	calls := 0
	err := ingest.Pack(context.Background(), t.TempDir(), out, func(_ context.Context, name string, args ...string) error {
		calls++
		return &runner.CommandError{Name: name, Stderr: "no space left on device", Err: testkit.ErrFakeExit1}
	}, 1024, 2048)
	if err == nil {
		t.Fatal("Pack with an always-failing mkfs = nil error, want the cap error")
	}
	if calls != 2 {
		t.Errorf("mkfs attempts = %d, want 2 (1024, then 2048, then stop at the cap)", calls)
	}
}

// TestPackRefusesANonSpaceFailure: a mkfs failure that does not look like
// "too small" is returned as-is, not retried.
func TestPackRefusesANonSpaceFailure(t *testing.T) {
	out := filepath.Join(t.TempDir(), ingest.ArtifactFileName)
	calls := 0
	err := ingest.Pack(context.Background(), t.TempDir(), out, func(_ context.Context, name string, args ...string) error {
		calls++
		return &runner.CommandError{Name: name, Stderr: "mkfs.ext4: bad blocksize", Err: testkit.ErrFakeExit1}
	}, 1024, 1<<20)
	if err == nil {
		t.Fatal("Pack with a non-space mkfs failure = nil error, want the failure")
	}
	if calls != 1 {
		t.Errorf("mkfs attempts = %d, want 1 (a non-space failure must not be retried)", calls)
	}
}
