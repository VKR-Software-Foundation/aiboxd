package tests

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/sweep"
)

// sweepCgroupRuntime is sweepRuntime with the cgroup root pointed at a temp dir.
func sweepCgroupRuntime(t *testing.T) (*sweep.Sweeper, string, string, string) {
	t.Helper()
	base := t.TempDir()
	const execBase = "firecracker-v1.17.0-x86_64"
	cgRoot := t.TempDir()
	r := sweep.New(config.Config{
		ExecPath:   "/opt/firecracker/" + execBase,
		ChrootBase: base,
		Cgroup:     config.CgroupConfig{Root: cgRoot},
	})
	level := filepath.Join(base, execBase)
	if err := os.MkdirAll(level, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", level, err)
	}
	return r, base, level, cgRoot
}

// TestSweepOrphansRemovesPerVMCgroups pins that sweeping a dead jail also
// removes its leaf cgroup and keeps the shared parent.
func TestSweepOrphansRemovesPerVMCgroups(t *testing.T) {
	r, _, level, cgRoot := sweepCgroupRuntime(t)
	mkJail(t, level, "sb-1", map[string]string{"fc.json": "{}"})
	mkJail(t, level, "sb-2", map[string]string{"fc.json": "{}"})
	parent := filepath.Join(cgRoot, "aiboxd")
	for _, id := range []string{"sb-1", "sb-2"} {
		if err := os.MkdirAll(filepath.Join(parent, id), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var lines []string
	swept, killed, kept, err := r.SweepOrphans(context.Background(), func(f string, a ...any) {
		lines = append(lines, strings.TrimSpace(fmt.Sprintf(f, a...)))
	})
	if err != nil {
		t.Fatalf("SweepOrphans: %v", err)
	}
	if swept != 2 || killed != 0 || kept != 0 {
		t.Fatalf("swept=%d killed=%d kept=%d, want 2/0/0 (log: %v)", swept, killed, kept, lines)
	}
	for _, id := range []string{"sb-1", "sb-2"} {
		if _, err := os.Stat(filepath.Join(parent, id)); !os.IsNotExist(err) {
			t.Errorf("leaf cgroup %s survived the sweep (err %v)", id, err)
		}
	}
	if _, err := os.Stat(parent); err != nil {
		t.Fatalf("parent cgroup %s was removed by the sweep: %v", parent, err)
	}
}

// TestSweepCgroupCleanupFailureIsLoggedAndNonFatal pins that a cgroup removal
// failure is a warning line, not a failed sweep, and does not stop the jail
// removal.
func TestSweepCgroupCleanupFailureIsLoggedAndNonFatal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can remove a directory regardless of its permission bits")
	}
	r, _, level, cgRoot := sweepCgroupRuntime(t)
	dir, _ := mkJail(t, level, "sb-1", map[string]string{"fc.json": "{}"})
	parent := filepath.Join(cgRoot, "aiboxd")
	leaf := filepath.Join(parent, "sb-1")
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })

	var lines []string
	swept, killed, kept, err := r.SweepOrphans(context.Background(), func(f string, a ...any) {
		lines = append(lines, strings.TrimSpace(fmt.Sprintf(f, a...)))
	})
	if err != nil {
		t.Fatalf("SweepOrphans = %v, want nil despite the cgroup cleanup failure", err)
	}
	if swept != 1 || killed != 0 || kept != 0 {
		t.Fatalf("swept=%d killed=%d kept=%d, want 1/0/0 (log: %v)", swept, killed, kept, lines)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("jail %s survived a sweep with a failing cgroup cleanup: %v", dir, err)
	}
	found := false
	for _, line := range lines {
		if strings.Contains(line, "cgroup") && strings.Contains(line, leaf) {
			found = true
		}
	}
	if !found {
		t.Errorf("no warning line named the cgroup cleanup failure; log: %v", lines)
	}
}
