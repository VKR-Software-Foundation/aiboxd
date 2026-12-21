// Package testkit holds the test-only helpers the artifact slices' tests share:
// string and error assertions, and the reflink environment probes.
//
// It is TEST-ONLY by contract: no production file in this slice may import it;
// tests/imports_test.go fails if one does. The helpers take and return plain
// values and import no testing package: the _test.go callers own every
// t.Skip/t.Fatal decision.
package testkit

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

// ErrReflinkUnsupported is wrapped by RequireReflink when the probe command
// fails because the filesystem cannot satisfy `cp --reflink=always`.
var ErrReflinkUnsupported = errors.New("reflink unsupported")

// ReflinkTempDir creates and returns a temp directory under the repository home
// tree. The caller owns cleanup and must register it (e.g.
// t.Cleanup(func() { os.RemoveAll(dir) })).
//
// It deliberately does NOT use t.TempDir() blindly: /tmp is tmpfs in this
// environment and tmpfs cannot reflink. The home tree is btrfs here. Override
// with AIBOXD_REFLINK_TMPDIR when the layout differs.
func ReflinkTempDir() (string, error) {
	base := os.Getenv("AIBOXD_REFLINK_TMPDIR")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("UserHomeDir: %w", err)
		}
		base = filepath.Join(home, ".cache", "aiboxd-artifact-tests")
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", fmt.Errorf("mkdir %s: %w", base, err)
	}
	dir, err := os.MkdirTemp(base, "artifacts-")
	if err != nil {
		return "", fmt.Errorf("MkdirTemp in %s: %w", base, err)
	}
	return dir, nil
}

// RequireReflink reports whether dir's filesystem can satisfy
// `cp --reflink=always`. It returns nil when the probe succeeds and an error
// wrapping ErrReflinkUnsupported, naming dir, cp's error/output and the
// AIBOXD_REFLINK_TMPDIR hint, when it does not. The probe is the very command
// the pipeline runs, so the skip condition cannot drift from the thing under
// test.
func RequireReflink(dir string) error {
	src := filepath.Join(dir, "reflink-probe-src")
	dst := filepath.Join(dir, "reflink-probe-dst")
	if err := os.WriteFile(src, []byte("probe"), 0o644); err != nil {
		return fmt.Errorf("write reflink probe: %w", err)
	}
	defer os.Remove(src)
	defer os.Remove(dst)
	if out, err := exec.Command("cp", "--reflink=always", src, dst).CombinedOutput(); err != nil {
		return fmt.Errorf("%w: filesystem at %s does not support reflink (cp --reflink=always: %v: %s); "+
			"set AIBOXD_REFLINK_TMPDIR to a btrfs/xfs directory",
			ErrReflinkUnsupported, dir, err, out)
	}
	return nil
}
