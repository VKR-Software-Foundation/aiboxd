package tests

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"aiboxd/internal/adapters/outbound/host"
)

// TestIsUnsupportedReflinkErrno classifies the clone failure: an errno the
// filesystem uses to refuse reflink is "unsupported", while an unrelated I/O
// failure must not be reported as "put this on btrfs".
func TestIsUnsupportedReflinkErrno(t *testing.T) {
	for _, tc := range []struct {
		errno syscall.Errno
		want  bool
	}{
		{syscall.EOPNOTSUPP, true},
		{syscall.ENOTSUP, true},
		{syscall.EINVAL, true},
		{syscall.EXDEV, true},
		{syscall.ENOSYS, true},
		{syscall.EACCES, false},
		{syscall.ENOENT, false},
		{syscall.EIO, false},
		{syscall.EROFS, false},
	} {
		if got := host.IsUnsupportedReflinkErrno(tc.errno); got != tc.want {
			t.Errorf("IsUnsupportedReflinkErrno(%v) = %v, want %v", tc.errno, got, tc.want)
		}
	}
}

// TestReflinkUnsupportedErrorNamesPathAndRemedies is the operator-facing
// message: it must name the directory and both supported filesystems, say XFS
// needs reflink=1, say the daemon falls back to full copies, and list the
// filesystems that cannot reflink.
func TestReflinkUnsupportedErrorNamesPathAndRemedies(t *testing.T) {
	dir := "/var/cache/aiboxd"
	err := host.ReflinkUnsupportedError(dir, syscall.EOPNOTSUPP)
	if !errors.Is(err, host.ErrReflinkUnsupported) {
		t.Fatalf("ReflinkUnsupportedError = %v, want errors.Is(..., ErrReflinkUnsupported)", err)
	}
	msg := err.Error()
	for _, want := range []string{dir, "reflink=1", "full copies", "ext4", "overlay", "tmpfs"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message does not contain %q:\n%s", want, msg)
		}
	}
	low := strings.ToLower(msg)
	for _, want := range []string{"btrfs", "xfs", "fall back"} {
		if !strings.Contains(low, want) {
			t.Errorf("message does not mention %q:\n%s", want, msg)
		}
	}
}

// TestProbeReflinkWithSupportedClone exercises the probe's happy path without
// depending on the test runner's filesystem, and proves the temp files are
// removed.
func TestProbeReflinkWithSupportedClone(t *testing.T) {
	dir := t.TempDir()
	var srcName, dstName string
	err := host.ProbeReflinkWith(dir, func(src, dst *os.File) error {
		srcName, dstName = src.Name(), dst.Name()
		return nil
	})
	if err != nil {
		t.Fatalf("ProbeReflinkWith(success) = %v", err)
	}
	if filepath.Dir(srcName) != dir || filepath.Dir(dstName) != dir {
		t.Errorf("probe files were created outside the cache dir: src=%s dst=%s", srcName, dstName)
	}
	assertDirEmpty(t, dir)
}

// TestProbeReflinkWithUnsupportedClone proves an unsupported clone maps to
// ErrReflinkUnsupported, names the directory, and leaves no probe file behind.
func TestProbeReflinkWithUnsupportedClone(t *testing.T) {
	dir := t.TempDir()
	err := host.ProbeReflinkWith(dir, func(_, _ *os.File) error {
		return syscall.EOPNOTSUPP
	})
	if !errors.Is(err, host.ErrReflinkUnsupported) {
		t.Fatalf("ProbeReflinkWith(EOPNOTSUPP) = %v, want ErrReflinkUnsupported", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, dir) || !strings.Contains(strings.ToLower(msg), "btrfs") {
		t.Errorf("unsupported error does not name the dir and btrfs:\n%s", msg)
	}
	assertDirEmpty(t, dir)
}

// TestProbeReflinkWithOtherCloneError distinguishes an unexpected I/O error
// from an unsupported filesystem.
func TestProbeReflinkWithOtherCloneError(t *testing.T) {
	dir := t.TempDir()
	err := host.ProbeReflinkWith(dir, func(_, _ *os.File) error {
		return syscall.EIO
	})
	if err == nil {
		t.Fatal("ProbeReflinkWith(EIO) = nil")
	}
	if errors.Is(err, host.ErrReflinkUnsupported) {
		t.Fatalf("an I/O error was misclassified as unsupported reflink: %v", err)
	}
	if !strings.Contains(err.Error(), dir) {
		t.Errorf("the error does not name the cache dir %q: %v", dir, err)
	}
	assertDirEmpty(t, dir)
}

// TestProbeReflinkReportsUnusableCacheDir covers an unwritable/nonexistent
// cache dir: the probe fails with the path and does not classify it as a
// reflink-capability refusal.
func TestProbeReflinkReportsUnusableCacheDir(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	called := false
	err := host.ProbeReflinkWith(missing, func(_, _ *os.File) error {
		called = true
		return nil
	})
	if err == nil {
		t.Fatal("ProbeReflinkWith on a missing directory returned nil")
	}
	if called {
		t.Error("the clone callback ran although the source probe file could not be created")
	}
	if errors.Is(err, host.ErrReflinkUnsupported) {
		t.Fatalf("a missing cache dir was misclassified as unsupported reflink: %v", err)
	}
	if !strings.Contains(err.Error(), missing) {
		t.Errorf("the error does not name the cache dir %q: %v", missing, err)
	}
}

// TestProbeReflinkRejectsAnEmptyDir: an empty dir must not silently probe the
// process temp directory instead of the configured cache dir.
func TestProbeReflinkRejectsAnEmptyDir(t *testing.T) {
	called := false
	err := host.ProbeReflinkWith("", func(_, _ *os.File) error {
		called = true
		return nil
	})
	if err == nil {
		t.Fatal("ProbeReflinkWith(\"\") returned nil")
	}
	if called {
		t.Error("the clone callback ran for an empty cache dir")
	}
}

// TestProbeReflinkOnTempDir checks the real FICLONE probe against a writable
// temp dir. CI may be on tmpfs, overlayfs, ext4 or btrfs, so the environment
// result is accepted: either the clone works or it is reported as unsupported.
// Either way no probe file may remain.
func TestProbeReflinkOnTempDir(t *testing.T) {
	dir := t.TempDir()
	err := host.ProbeReflink(dir)
	if err != nil && !errors.Is(err, host.ErrReflinkUnsupported) {
		t.Fatalf("ProbeReflink on a writable temp dir = %v, want nil or ErrReflinkUnsupported", err)
	}
	assertDirEmpty(t, dir)
}

func assertDirEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("probe left files behind in %s: %v", dir, names)
	}
}
