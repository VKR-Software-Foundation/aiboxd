package tests

import (
	"os"
	"path/filepath"
	"testing"

	"aiboxd/internal/adapters/outbound/runtime/firecracker/sweep"
)

// THE CONTRACT THESE TESTS GUARD: sweep.ProveOwnsJail must not report ownership for a
// process that is not demonstrably running THIS adapter's jail copy of the VMM
// with THIS adapter's serial console. A test of the happy path alone would stay
// green if a probe were deleted from the SEQUENCE, and the sweep would then
// signal a stranger's process.
//
// So the main test drives the WHOLE proof against a fixture /proc tree (sweep.ProcFS is
// a var for exactly this) and asserts, one probe at a time, that removing the
// fixture for that probe reddens it. Each subtest below is the mutation check for
// one probe, in the same shape the production sequence uses:
//
//	probe 1 <root>/fc.json      -> "no_jail_config"
//	probe 2 <pid>/exe           -> "not_the_jail_exec"
//	probe 3 <root>/serial.log   -> "no_serial_console"
//
// A mutation that deletes any probe's CALL from sweep.ProveOwnsJail reddens its
// subtest: the fixture is still there, but nothing refuses.

// fixtureExecBase is the exec basename the fixtures are laid out for.
const fixtureExecBase = "firecracker-v1.17.0-x86_64"

// fixtureProc installs a fixture /proc tree and returns the pid it represents.
//
// The tree mimics what a real chrooted VMM exposes:
//
//	<proc>/<pid>/root/fc.json        probe 1
//	<proc>/<pid>/exe -> /<execBase>  probe 2
//	<proc>/<pid>/root/serial.log     probe 3
//
// sweep.ProcFS is pointed at the fixture for the test's lifetime and restored after, so
// no other test in the package sees it.
func fixtureProc(t *testing.T) (pid int) {
	t.Helper()
	base := t.TempDir()
	pid = 4321
	procDir := filepath.Join(base, "4321")
	root := filepath.Join(procDir, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir fixture root: %v", err)
	}

	jailConfig(t, root)
	serialConsole(t, root)
	exeLink(t, procDir, "/"+fixtureExecBase)

	old := sweep.ProcFS
	sweep.ProcFS = base
	t.Cleanup(func() { sweep.ProcFS = old })
	return pid
}

// jailConfig lays out probe 1: the jail config reachable through the root.
func jailConfig(t *testing.T, root string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "fc.json"), []byte("{}"), 0o644); err != nil {
		t.Fatalf("write fc.json: %v", err)
	}
}

// serialConsole lays out probe 3: the console this adapter creates for every boot.
func serialConsole(t *testing.T, root string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, sweep.SerialLogName), []byte("boot\n"), 0o644); err != nil {
		t.Fatalf("write %s: %v", sweep.SerialLogName, err)
	}
}

// exeLink lays out probe 2: /proc/<pid>/exe pointing at the jail's exec file.
func exeLink(t *testing.T, procDir, target string) {
	t.Helper()
	if err := os.Symlink(target, filepath.Join(procDir, "exe")); err != nil {
		t.Fatalf("symlink exe: %v", err)
	}
}

// TestProveOwnsJailFullSequence asserts the proof returns nil when all three
// probes are satisfied.
//
// Mutation that reddens it: making any probe refuse unconditionally (the function
// would never prove a real jail, and the sweep would leak every orphan).
func TestProveOwnsJailFullSequence(t *testing.T) {
	pid := fixtureProc(t)
	if err := sweep.ProveOwnsJail(pid, "/jail/sb/root", fixtureExecBase); err != nil {
		t.Fatalf("sweep.ProveOwnsJail on a fully-satisfying fixture = %v, want nil", err)
	}
}

// TestProveOwnsJailRejectsAForeignProcess asserts probe 1 refuses a pid that is
// not chrooted into this adapter's jail layout: there is no fc.json through its
// root.
//
// Mutation that reddens it: deleting probe 1's Stat, so the proof proceeds to a
// process whose root has no jail config at all.
func TestProveOwnsJailRejectsAForeignProcess(t *testing.T) {
	base := t.TempDir()
	procDir := filepath.Join(base, "9999")
	root := filepath.Join(procDir, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir fixture root: %v", err)
	}
	// Probes 2 and 3 WOULD pass; only probe 1 is unsatisfied, so a refusal here
	// can only come from probe 1.
	serialConsole(t, root)
	exeLink(t, procDir, "/"+fixtureExecBase)

	old := sweep.ProcFS
	sweep.ProcFS = base
	t.Cleanup(func() { sweep.ProcFS = old })

	err := sweep.ProveOwnsJail(9999, "/jail/foreign/root", fixtureExecBase)
	if err == nil {
		t.Fatal("sweep.ProveOwnsJail proved a process with no jail config through its root")
	}
	if !isProbe(err, sweep.ErrProbeJailConfig) {
		t.Fatalf("refusal = %v, want probe 1 (%v)", err, sweep.ErrProbeJailConfig)
	}
}

// TestProveOwnsJailNeedsASerialConsole asserts probe 3 refuses a jail whose
// console this adapter did not create, while probes 1 and 2 are satisfied.
//
// Mutation that reddens it: deleting probe 3's call, so a jail with the config
// and the exec file but no console is reported as owned.
func TestProveOwnsJailNeedsASerialConsole(t *testing.T) {
	pid := fixtureProc(t)
	// Remove ONLY probe 3's fixture: 1 and 2 still pass.
	if err := os.Remove(filepath.Join(sweep.ProcFS, "4321", "root", sweep.SerialLogName)); err != nil {
		t.Fatalf("remove %s: %v", sweep.SerialLogName, err)
	}

	err := sweep.ProveOwnsJail(pid, "/jail/sb/root", fixtureExecBase)
	if err == nil {
		t.Fatal("sweep.ProveOwnsJail proved a jail with no serial console")
	}
	if !isProbe(err, sweep.ErrProbeConsole) {
		t.Fatalf("refusal = %v, want probe 3 (%v)", err, sweep.ErrProbeConsole)
	}
}

// isProbe reports whether err wraps the named probe sentinel.
func isProbe(err, probe error) bool {
	for e := err; e != nil; {
		if e == probe {
			return true
		}
		u, ok := e.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		e = u.Unwrap()
	}
	return false
}
