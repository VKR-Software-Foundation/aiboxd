package tests

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/process"
	"aiboxd/internal/domain/sandbox/model"
)

// cgroupStopController builds a controller whose cgroup root is root, and a
// jail directory whose basename is the sandbox id "sb-1".
func cgroupStopController(t *testing.T, cgRoot string, disable bool) (*process.Controller, string) {
	t.Helper()
	raw := config.Config{
		JailerPath: "/nonexistent/jailer",
		ExecPath:   "/nonexistent/firecracker",
		ChrootBase: t.TempDir(),
		NetNSDir:   "/var/run/netns",
		Cgroup:     config.CgroupConfig{Root: cgRoot, Disabled: disable},
	}
	cfg, err := config.New(raw)
	if err != nil {
		t.Fatalf("config.New: %v", err)
	}
	jailDir := filepath.Join(t.TempDir(), "sb-1")
	if err := os.MkdirAll(filepath.Join(jailDir, "root"), 0o755); err != nil {
		t.Fatal(err)
	}
	return process.New(cfg), jailDir
}

// TestStopRemovesThePerVMCgroup pins that Stop cleans the leaf cgroup after the
// VMM is dead and the jail tree is gone, and leaves the shared parent alone.
func TestStopRemovesThePerVMCgroup(t *testing.T) {
	cgRoot := t.TempDir()
	rt, jailDir := cgroupStopController(t, cgRoot, false)
	parent := filepath.Join(cgRoot, "aiboxd")
	leaf := filepath.Join(parent, "sb-1")
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	sleeper := startSleeper(t)
	m := boot.NewMachineWithCgroup(model.MachineRef(sleeper.Process.Pid), nil, "", model.Attachment{}, jailDir, cgRoot)

	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	_ = sleeper.Wait()
	if _, err := os.Stat(leaf); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("leaf cgroup %s survived Stop: %v", leaf, err)
	}
	if _, err := os.Stat(parent); err != nil {
		t.Fatalf("parent cgroup %s was removed by Stop: %v", parent, err)
	}
}

// TestStopCgroupCleanupFailureIsNonFatal pins that a cgroup that could not be
// removed does not turn a successful stop into a failure.
func TestStopCgroupCleanupFailureIsNonFatal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can remove a directory regardless of its permission bits")
	}
	cgRoot := t.TempDir()
	rt, jailDir := cgroupStopController(t, cgRoot, false)
	parent := filepath.Join(cgRoot, "aiboxd")
	leaf := filepath.Join(parent, "sb-1")
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	sleeper := startSleeper(t)
	m := boot.NewMachineWithCgroup(model.MachineRef(sleeper.Process.Pid), nil, "", model.Attachment{}, jailDir, cgRoot)

	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop = %v, want nil despite the cgroup cleanup failure", err)
	}
	_ = sleeper.Wait()
	if _, err := os.Stat(jailDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("jail tree %s survived Stop: %v", jailDir, err)
	}
}

// TestStopDoesNotTouchCgroupsWhenDisabled pins the explicit opt-out.
func TestStopDoesNotTouchCgroupsWhenDisabled(t *testing.T) {
	cgRoot := t.TempDir()
	rt, jailDir := cgroupStopController(t, cgRoot, true)
	parent := filepath.Join(cgRoot, "aiboxd")
	leaf := filepath.Join(parent, "sb-1")
	if err := os.MkdirAll(leaf, 0o755); err != nil {
		t.Fatal(err)
	}
	m := boot.NewMachineWithCgroup(model.MachineRef(1<<22), nil, "", model.Attachment{}, jailDir, cgRoot)

	if err := rt.Stop(context.Background(), m); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := os.Stat(leaf); err != nil {
		t.Fatalf("disabled cgroup config still removed %s: %v", leaf, err)
	}
}
