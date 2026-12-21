// Package testkit holds the test-only helpers the artifact slices' tests share:
// string and error assertions, and the reflink environment probes.
//
// It is TEST-ONLY by contract: no production file in this slice may import it;
// tests/imports_test.go fails if one does.
package testkit

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// EqualStrings compares two string slices element-wise.
func EqualStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ErrFakeExit1 stands in for cp's exit status in the failure-path tests.
var ErrFakeExit1 = errors.New("exit status 1")

// ReflinkTempDir returns a temp directory under the repository home tree.
//
// It deliberately does NOT use t.TempDir() blindly: /tmp is tmpfs in this
// environment and tmpfs cannot reflink. The home tree is btrfs here. Override
// with AIBOXD_REFLINK_TMPDIR when the layout differs.
func ReflinkTempDir(t *testing.T) string {
	t.Helper()
	base := os.Getenv("AIBOXD_REFLINK_TMPDIR")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatalf("UserHomeDir: %v", err)
		}
		base = filepath.Join(home, ".cache", "aiboxd-artifact-tests")
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", base, err)
	}
	dir, err := os.MkdirTemp(base, "artifacts-")
	if err != nil {
		t.Fatalf("MkdirTemp in %s: %v", base, err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// RequireReflink skips t when dir's filesystem cannot satisfy
// `cp --reflink=always`. The probe is the very command the pipeline runs, so
// the skip condition cannot drift from the thing under test.
func RequireReflink(t *testing.T, dir string) {
	t.Helper()
	src := filepath.Join(dir, "reflink-probe-src")
	dst := filepath.Join(dir, "reflink-probe-dst")
	if err := os.WriteFile(src, []byte("probe"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(src)
	defer os.Remove(dst)
	if out, err := exec.Command("cp", "--reflink=always", src, dst).CombinedOutput(); err != nil {
		t.Skipf("filesystem at %s does not support reflink (cp --reflink=always: %v: %s); "+
			"set AIBOXD_REFLINK_TMPDIR to a btrfs/xfs directory", dir, err, out)
	}
}
