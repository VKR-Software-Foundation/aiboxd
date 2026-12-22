package tests

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/proc"
)

// cgroupCfg builds a config whose cgroup root is a temp dir.
func cgroupCfg(t *testing.T, root string) config.Config {
	t.Helper()
	c := baseConfig()
	c.Cgroup.Root = root
	cfg, err := config.New(c)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return cfg
}

// TestRemoveCgroupRemovesLeafAndKeepsParent pins the cleanup contract: the
// per-sandbox leaf goes, the shared aiboxd parent stays, and a missing leaf is
// success (idempotent).
func TestRemoveCgroupRemovesLeafAndKeepsParent(t *testing.T) {
	root := t.TempDir()
	cfg := cgroupCfg(t, root)
	parent := filepath.Join(root, "aiboxd")
	leaf := filepath.Join(parent, "sb-1")
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(leaf, "memory.max"), []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := proc.RemoveCgroup(cfg, "sb-1"); err != nil {
		t.Fatalf("RemoveCgroup: %v", err)
	}
	if _, err := os.Stat(leaf); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("leaf cgroup %s survived: %v", leaf, err)
	}
	if _, err := os.Stat(parent); err != nil {
		t.Fatalf("parent cgroup %s was removed or broken: %v", parent, err)
	}
	// Second removal is a no-op success.
	if err := proc.RemoveCgroup(cfg, "sb-1"); err != nil {
		t.Fatalf("second RemoveCgroup: %v", err)
	}
	if _, err := os.Stat(parent); err != nil {
		t.Fatalf("parent cgroup %s disappeared after idempotent removal: %v", parent, err)
	}
}

// TestRemoveCgroupRefusesAnUnsafeID pins that cleanup can never be pointed at
// the parent itself.
func TestRemoveCgroupRefusesAnUnsafeID(t *testing.T) {
	root := t.TempDir()
	cfg := cgroupCfg(t, root)
	parent := filepath.Join(root, "aiboxd")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", ".", "..", "../aiboxd", "a/b"} {
		if err := proc.RemoveCgroup(cfg, bad); err == nil {
			t.Errorf("RemoveCgroup(%q) = nil, want refusal", bad)
		}
	}
	if _, err := os.Stat(parent); err != nil {
		t.Fatalf("parent cgroup %s was removed by an unsafe id: %v", parent, err)
	}
}
