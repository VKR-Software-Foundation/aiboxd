package firecracker

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// THE CONTRACT THESE TESTS GUARD: proveOwnsJail must not report ownership for a
// process that is not demonstrably running THIS adapter's jail copy of the VMM
// with THIS adapter's serial console. A test of the happy path alone would stay
// green if a probe were deleted from the SEQUENCE, and the sweep would then
// signal a stranger's process.
//
// So the main test drives the WHOLE proof against a fixture /proc tree (procFS is
// a var for exactly this) and asserts, one probe at a time, that removing the
// fixture for that probe reddens it. Each subtest below is the mutation check for
// one probe, in the same shape the production sequence uses:
//
//	probe 1 <root>/fc.json      -> "no_jail_config"
//	probe 2 <pid>/exe           -> "not_the_jail_exec"
//	probe 3 <root>/serial.log   -> "no_serial_console"
//
// A mutation that deletes any probe's CALL from proveOwnsJail reddens its
// subtest: the fixture is still there, but nothing refuses.

// fixtureProc builds a fake /proc holding one pid and returns the pid plus a
// function to add each probe's evidence.
type fixtureProc struct {
	t    *testing.T
	base string
	pid  int
}

func newFixtureProc(t *testing.T) *fixtureProc {
	t.Helper()
	f := &fixtureProc{t: t, base: t.TempDir(), pid: 4321}
	old := procFS
	procFS = f.base
	t.Cleanup(func() { procFS = old })
	if err := os.MkdirAll(filepath.Join(f.base, strconv.Itoa(f.pid), "root"), 0o755); err != nil {
		t.Fatalf("mkdir fixture proc root: %v", err)
	}
	return f
}

func (f *fixtureProc) root() string {
	return filepath.Join(f.base, strconv.Itoa(f.pid), "root")
}

func (f *fixtureProc) exeLink() string {
	return filepath.Join(f.base, strconv.Itoa(f.pid), "exe")
}

// jailConfig adds probe 1's evidence.
func (f *fixtureProc) jailConfig() {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.root(), "fc.json"), []byte("{}"), 0o644); err != nil {
		f.t.Fatalf("write fc.json: %v", err)
	}
}

// serialConsole adds probe 3's evidence.
func (f *fixtureProc) serialConsole() {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.root(), "serial.log"), []byte("boot\n"), 0o644); err != nil {
		f.t.Fatalf("write serial.log: %v", err)
	}
}

// exe points /proc/<pid>/exe at target (a symlink, as the kernel renders it).
func (f *fixtureProc) exe(target string) {
	f.t.Helper()
	if err := os.Symlink(target, f.exeLink()); err != nil {
		f.t.Fatalf("symlink exe: %v", err)
	}
}

const fixtureExecBase = "firecracker-v1.17.0-x86_64"

// TestProveOwnsJailRejectsAForeignProcess passes this test binary's own pid
// through the REAL /proc (procFS is left at its production value).
//
// Mutation that reddens it: deleting probe 1's stat. With nothing to fail on, a
// pid that never touched a jail is reported as owned.
func TestProveOwnsJailRejectsAForeignProcess(t *testing.T) {
	r := &Runtime{cfg: Config{ExecPath: "/opt/firecracker/" + fixtureExecBase}}

	err := r.proveOwnsJail(os.Getpid(), t.TempDir())
	if err == nil {
		t.Fatalf("proveOwnsJail(%d) = nil for this very test process: the sweep would "+
			"consider a pid it cannot prove and could signal it", os.Getpid())
	}
	if !errors.Is(err, errProbeJailConfig) {
		t.Fatalf("proveOwnsJail(%d) = %v, want the FIRST probe (%v): a foreign process "+
			"has no jail config visible through its root, and the error must name the "+
			"probe that failed", os.Getpid(), err, errProbeJailConfig)
	}
}

// TestProveOwnsJailFullSequence drives all three probes against a fixture.
//
// Every subtest names the mutation it catches. Deleting a probe's call from
// proveOwnsJail turns the matching subtest green-that-should-be-red, which is the
// failure mode these tests exist to prevent.
func TestProveOwnsJailFullSequence(t *testing.T) {
	t.Run("all three probes present is ownership", func(t *testing.T) {
		f := newFixtureProc(t)
		f.jailConfig()
		f.exe("/" + fixtureExecBase)
		f.serialConsole()

		if err := proveOwnsJail(f.pid, f.root(), fixtureExecBase); err != nil {
			t.Fatalf("proveOwnsJail = %v with every probe satisfied, want nil", err)
		}
	})

	t.Run("probe 1: no jail config", func(t *testing.T) {
		// Mutation: delete the fc.json stat. Everything else is still valid,
		// so a proof missing probe 1 would return nil here.
		f := newFixtureProc(t)
		f.exe("/" + fixtureExecBase)
		f.serialConsole()

		err := proveOwnsJail(f.pid, f.root(), fixtureExecBase)
		if !errors.Is(err, errProbeJailConfig) {
			t.Fatalf("proveOwnsJail = %v, want %v", err, errProbeJailConfig)
		}
	})

	t.Run("probe 2: not the jail exec", func(t *testing.T) {
		// Mutation: delete the checkJailExec call. The exe points at the HOST
		// copy, so a proof missing probe 2 would report ownership of a process
		// running this adapter's binary from outside a jail.
		f := newFixtureProc(t)
		f.jailConfig()
		f.exe("/opt/firecracker/" + fixtureExecBase)
		f.serialConsole()

		err := proveOwnsJail(f.pid, f.root(), fixtureExecBase)
		if !errors.Is(err, errProbeExecFile) {
			t.Fatalf("proveOwnsJail = %v, want %v", err, errProbeExecFile)
		}
	})

	t.Run("probe 2: unreadable exe", func(t *testing.T) {
		// Mutation: dropping the Readlink error branch (treating a vanished
		// process as owned).
		f := newFixtureProc(t)
		f.jailConfig()
		f.serialConsole()

		err := proveOwnsJail(f.pid, f.root(), fixtureExecBase)
		if !errors.Is(err, errProbeExecFile) {
			t.Fatalf("proveOwnsJail with no exe link = %v, want %v", err, errProbeExecFile)
		}
	})

	t.Run("probe 3: no serial console", func(t *testing.T) {
		// Mutation: delete the probeJailFiles call. Probes 1 and 2 are
		// satisfied, so a proof missing probe 3 would return nil for a jail
		// this adapter never booted.
		f := newFixtureProc(t)
		f.jailConfig()
		f.exe("/" + fixtureExecBase)

		err := proveOwnsJail(f.pid, f.root(), fixtureExecBase)
		if !errors.Is(err, errProbeConsole) {
			t.Fatalf("proveOwnsJail = %v, want %v", err, errProbeConsole)
		}
	})
}

// TestProveOwnsJailNeedsASerialConsole is the brief's named subtest, kept under
// its name: a jail with no serial.log is not proven.
//
// Mutation that reddens it: removing probe 3.
func TestProveOwnsJailNeedsASerialConsole(t *testing.T) {
	f := newFixtureProc(t)
	f.jailConfig()
	f.exe("/" + fixtureExecBase)
	// No serial.log.

	if err := proveOwnsJail(f.pid, f.root(), fixtureExecBase); !errors.Is(err, errProbeConsole) {
		t.Fatalf("proveOwnsJail = %v, want %v: this jail was not booted by this adapter", err, errProbeConsole)
	}
}
