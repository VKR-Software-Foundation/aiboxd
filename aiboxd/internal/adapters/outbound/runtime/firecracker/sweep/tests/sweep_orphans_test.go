package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/sweep"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// sweepRuntime builds a Sweeper pointed at a temp chroot base WITHOUT Boot: the
// executor only needs cfg.ChrootBase and cfg.ExecPath (its basename is the one
// level the sweep scans). No VM is ever started, and no test in this file calls
// Boot.
func sweepRuntime(t *testing.T) (*sweep.Sweeper, string, string) {
	t.Helper()
	base := t.TempDir()
	const execBase = "firecracker-v1.17.0-x86_64"
	r := sweep.New(config.Config{
		ExecPath:   "/opt/firecracker/" + execBase,
		ChrootBase: base,
	})
	// <ChrootBase>/<exec-base> is the only level the sweep scans.
	level := filepath.Join(base, execBase)
	if err := os.MkdirAll(level, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", level, err)
	}
	return r, base, level
}

// mkJail creates <level>/<id>/root with the named files and returns the dirs.
func mkJail(t *testing.T, level, id string, files map[string]string) (dir, root string) {
	t.Helper()
	dir = filepath.Join(level, id)
	root = filepath.Join(dir, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", root, err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s/%s: %v", root, name, err)
		}
	}
	return dir, root
}

// TestSweepOrphansRemovesStaleJailDirs covers the two litter classes that need
// no proof: a jail that was never booted (no pid file) and a jail whose pid is
// long dead.
//
// Mutation that reddens it: making a missing pid file (or a dead pid) keep the
// jail — both directories survive and swept != 2.
//
// The dead pid must be one that cannot be alive on any host, so the test is not
// racing whichever process happens to hold a small number: 2^22-1 is above
// /proc/sys/kernel/pid_max's default and Linux refuses to allocate it.
func TestSweepOrphansRemovesStaleJailDirs(t *testing.T) {
	r, _, level := sweepRuntime(t)

	// 1. booted then interrupted before the jailer wrote a pid file.
	noPid, _ := mkJail(t, level, "alpine_3.20", map[string]string{
		"fc.json":    "{}",
		"serial.log": "boot\n",
	})
	// 2. a proper jail whose pid is dead.
	deadDir, deadRoot := mkJail(t, level, "sb-1", map[string]string{
		"fc.json":    "{}",
		"serial.log": "boot\n",
	})
	if err := os.WriteFile(filepath.Join(deadRoot, "firecracker-v1.17.0-x86_64.pid"), []byte("4194303\n"), 0o644); err != nil {
		t.Fatalf("write pid file: %v", err)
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
	for _, dir := range []string{noPid, deadDir} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("jail %s survived the sweep (stat err %v): it is litter and must be "+
				"removed", dir, err)
		}
	}
}

// TestSweepOrphansKeepsAndLogsAJailWhosePidItCannotProve is the executor half of
// the safety contract: a live pid the proof rejects leaves the directory in
// place and produces ONE log line naming the jail, the pid and the failed probe.
//
// os.Getpid() is the live pid: it is alive, it is not a zombie, and it is not a
// jailed VMM, so every proof probe fails on it.
//
// Mutation that reddens it: skipping DecideSweep and killing whatever the pid
// file names. This test process would SIGKILL itself, so the failure is
// unmissable; a mutation that merely SIGTERMs would leave kept==0 and the dir
// gone, which is also asserted.
func TestSweepOrphansKeepsAndLogsAJailWhosePidItCannotProve(t *testing.T) {
	r, _, level := sweepRuntime(t)

	dir, root := mkJail(t, level, "sb-2", map[string]string{
		"fc.json":    "{}",
		"serial.log": "boot\n",
	})
	if err := os.WriteFile(filepath.Join(root, "firecracker-v1.17.0-x86_64.pid"),
		[]byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		t.Fatalf("write pid file: %v", err)
	}

	var lines []string
	swept, killed, kept, err := r.SweepOrphans(context.Background(), func(f string, a ...any) {
		lines = append(lines, strings.TrimSpace(fmt.Sprintf(f, a...)))
	})
	if err != nil {
		t.Fatalf("SweepOrphans: %v", err)
	}
	if swept != 0 || killed != 0 || kept != 1 {
		t.Fatalf("swept=%d killed=%d kept=%d, want 0/0/1 (log: %v)", swept, killed, kept, lines)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("jail %s was removed even though ownership could not be proven: %v", dir, err)
	}
	if len(lines) != 1 {
		t.Fatalf("kept-jail log lines = %d, want exactly 1: %v", len(lines), lines)
	}
	for _, want := range []string{"cannot prove", dir} {
		if !strings.Contains(lines[0], want) {
			t.Fatalf("kept-jail log line %q does not contain %q", lines[0], want)
		}
	}
}

// TestSweepOrphansMissingChrootBaseIsNotAnError: the sweep runs at startup,
// before the jailer has ever created <ChrootBase>/<exec-base>. A missing
// directory means "swept nothing", not a startup error.
//
// Mutation that reddens it: returning the ReadDir error, which would make a
// fresh host fail to start its control plane.
func TestSweepOrphansMissingChrootBaseIsNotAnError(t *testing.T) {
	base := t.TempDir()
	r := sweep.New(config.Config{
		ExecPath:   "/opt/firecracker/firecracker-v1.17.0-x86_64",
		ChrootBase: base, // <base>/<exec-base> deliberately absent
	})
	swept, killed, kept, err := r.SweepOrphans(context.Background(), func(string, ...any) {})
	if err != nil {
		t.Fatalf("SweepOrphans on a missing jail level: %v, want nil", err)
	}
	if swept != 0 || killed != 0 || kept != 0 {
		t.Fatalf("swept/killed/kept = %d/%d/%d, want 0/0/0", swept, killed, kept)
	}
}
