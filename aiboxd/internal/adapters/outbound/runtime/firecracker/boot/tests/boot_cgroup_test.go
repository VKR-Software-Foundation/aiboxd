package tests

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	boot "aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
)

// TestBootCgroupDisabledOmitsJailerArgs pins that an explicit disable removes
// every cgroup flag from the jailer argv.
func TestBootCgroupDisabledOmitsJailerArgs(t *testing.T) {
	h := newHarnessWithConfig(t, nil, func(c *config.Config) {
		c.Cgroup.Disabled = true
	})
	if _, err := h.rt.Boot(context.Background(), h.spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	for _, arg := range h.readArgv(t) {
		if strings.HasPrefix(arg, "--cgroup") || arg == "--parent-cgroup" {
			t.Errorf("disabled cgroup config still passed %q to the jailer", arg)
		}
	}
}

// TestBootCgroupFailureIsHardErrorAndCleansLeaf pins both halves of the
// default-on contract: a jailer that refuses its cgroup args fails the boot
// (no silent fallback), and the per-sandbox leaf cgroup the jailer may have
// created is removed while the shared parent stays.
func TestBootCgroupFailureIsHardErrorAndCleansLeaf(t *testing.T) {
	cgRoot := t.TempDir()
	h := newHarnessWithConfig(t, map[string]string{
		"FAKE_EXIT":   "1",
		"FAKE_STDERR": "Failed to create cgroup: Permission denied",
	}, func(c *config.Config) {
		c.Cgroup.Root = cgRoot
	})
	parent := filepath.Join(cgRoot, "aiboxd")
	leaf := filepath.Join(parent, h.spec.SandboxID)
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}

	_, err := h.rt.Boot(context.Background(), h.spec)
	if err == nil {
		t.Fatal("Boot = nil, want the jailer's cgroup failure surfaced")
	}
	var exitErr *boot.JailerExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("Boot err = %v (%T), want *JailerExitError", err, err)
	}
	if !strings.Contains(err.Error(), "Failed to create cgroup") {
		t.Errorf("Boot err = %v, want the jailer stderr quoted", err)
	}
	if _, statErr := os.Stat(leaf); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("leaf cgroup %s survived a failed boot: %v", leaf, statErr)
	}
	if _, statErr := os.Stat(parent); statErr != nil {
		t.Fatalf("parent cgroup %s was removed by a failed boot: %v", parent, statErr)
	}
}

// TestBootCgroupCleanupFailureDoesNotHideTheBootError pins that cgroup cleanup
// is non-fatal on a boot that already failed: the original error stays
// matchable with errors.Is.
func TestBootCgroupCleanupFailureDoesNotHideTheBootError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can remove a directory regardless of its permission bits")
	}
	cgRoot := t.TempDir()
	h := newHarnessWithConfig(t, map[string]string{
		"FAKE_EXIT": "1",
	}, func(c *config.Config) {
		c.Cgroup.Root = cgRoot
	})
	parent := filepath.Join(cgRoot, "aiboxd")
	leaf := filepath.Join(parent, h.spec.SandboxID)
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })

	_, err := h.rt.Boot(context.Background(), h.spec)
	if err == nil {
		t.Fatal("Boot = nil, want the original jailer failure")
	}
	var exitErr *boot.JailerExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("Boot err = %v, want the original *JailerExitError preserved despite cgroup cleanup failure", err)
	}
}
