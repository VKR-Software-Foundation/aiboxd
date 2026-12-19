package firecracker

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strconv"
)

// THE OWNERSHIP PROOF, and why it is three probes rather than one.
//
// The startup sweep finds a jail directory and a pid file naming a LIVE pid. It
// must signal that pid only if it can show the pid is the VMM this adapter
// booted INTO THIS JAIL. Every signal that is not proven is a SIGKILL sent to a
// process that may belong to somebody else, so the default is "cannot prove,
// keep the jail and log one line".
//
// What is NOT used, deliberately: a string comparison of readlink
// /proc/<pid>/root against the jail root. ports/runtime.go:99-102 bans it and
// the demo demonstrates why (run.sh:631-636): a correctly confined child printed
// "/" as its root, so the comparison fails exactly when the process is right.
// The probes here are reachability and identity through the process's own root
// and its own executable, which are namespace-independent.
//
// The three probes, each with a named error so the kept-jail log line can say
// WHICH one failed:
//
//  1. /proc/<pid>/root/fc.json exists. The jailer writes fc.json into the jail
//     root before exec (writeConfig), so a process whose root shows it is
//     chrooted into SOME jail this layout created.
//  2. readlink /proc/<pid>/exe, cleaned, is "/<exec-base>". The jailer copies the
//     exec file into <chroot>/<exec-file-name> and execs it AFTER chroot, so the
//     process's own exe resolves to the bare basename inside its new root. This
//     is what separates "a jail this adapter made" from "some other jail shaped
//     the same way": the exe is this adapter's configured binary.
//  3. /proc/<pid>/root/serial.log exists. serial.log is the VMM's own console
//     output, created by launch() for every boot this adapter performs, so its
//     presence is the record that THIS adapter booted this jail. A jailer
//     directory left by anything else has no reason to contain it.
//
// Each probe is a separate function so the order is readable and so a test can
// reach the later ones: no unprivileged test can chroot itself into a jail, so
// probe 1 is exercised by its failure on a foreign pid and probes 2 and 3 by
// their own pure functions.
var (
	// errProbeJailConfig is probe 1: the jail config is not visible through the
	// process's root, so it is not chrooted into a jail of this layout.
	errProbeJailConfig = errors.New("firecracker: cannot prove jail ownership: no fc.json visible through /proc/<pid>/root")

	// errProbeExecFile is probe 2: the process is not running the jail's own
	// copy of the exec file.
	errProbeExecFile = errors.New("firecracker: cannot prove jail ownership: /proc/<pid>/exe is not the jail copy of the exec file")

	// errProbeConsole is probe 3: the jail has no serial console, so this
	// adapter's launch did not create it.
	errProbeConsole = errors.New("firecracker: cannot prove jail ownership: no serial.log visible through /proc/<pid>/root")
)

// proveOwnsJail reports whether pid is a VMM this adapter booted into jailRoot,
// for the adapter configured with execBase.
//
// It never signals and never mutates: it only reads /proc. A nil return is the
// only licence the sweep has to send SIGKILL to pid.
func (r *Runtime) proveOwnsJail(pid int, jailRoot string) error {
	return proveOwnsJail(pid, jailRoot, r.execBase())
}

// procFS is the filesystem /proc is mounted on.
//
// It is a var only so a test can point the proof at a fixture tree: probes 2 and
// 3 can only be reached by a process whose /proc/<pid>/root really contains
// fc.json, and no unprivileged test can chroot a child into a jail. Without this
// seam the test could only exercise the probe HELPERS, and a mutation that
// deleted a probe's CALL from the sequence would stay green — which is exactly
// the safety property being tested. Production never writes it.
var procFS = "/proc"

// proveOwnsJail is the same proof without a *Runtime, so a probe value can carry
// just the exec basename. jailRoot is accepted for the error messages and to keep
// the call sites self-describing; the probes read through <proc>/<pid>/root,
// which is the only reachability that is namespace-independent.
func proveOwnsJail(pid int, jailRoot, execBase string) error {
	if pid <= 0 {
		return fmt.Errorf("%w: pid %d is not a process", errProbeJailConfig, pid)
	}
	procDir := filepath.Join(procFS, strconv.Itoa(pid))
	procRoot := filepath.Join(procDir, "root")

	// 1. It is chrooted into a jail of this layout.
	if _, err := os.Stat(filepath.Join(procRoot, "fc.json")); err != nil {
		return fmt.Errorf("%w: (jail root %s) %s/fc.json: %v", errProbeJailConfig, jailRoot, procRoot, err)
	}

	// 2. It runs the jail's own copy of this adapter's exec file.
	exe, err := os.Readlink(filepath.Join(procDir, "exe"))
	if err != nil {
		return fmt.Errorf("%w: readlink %s/exe: %v", errProbeExecFile, procDir, err)
	}
	if err := checkJailExec(exe, execBase); err != nil {
		return err
	}

	// 3. This adapter booted this jail: its serial console is here.
	return probeJailFiles(procRoot, serialLogName)
}

// checkJailExec decides probe 2 for one readlink result.
//
// path.Clean, not filepath: /proc/<pid>/exe is a magic symlink and its target is
// a path inside the target's OWN mount namespace, always slash-separated. The
// jailer execs <chroot>/<exec-file-name>, so from inside the chroot that path is
// "/<exec-file-name>" — a bare basename at the root, with no directory.
func checkJailExec(exe, execBase string) error {
	want := "/" + execBase
	if got := path.Clean(exe); got != want {
		return fmt.Errorf("%w: /proc/<pid>/exe is %q, want %q", errProbeExecFile, got, want)
	}
	return nil
}

// probeJailFiles is probe 3: the console file this adapter creates for every
// boot must be reachable through the process's root.
//
// root is a /proc/<pid>/root path in production; a plain directory is accepted
// too, which is what lets the test assert the probe without chrooting anything.
func probeJailFiles(root, name string) error {
	if _, err := os.Stat(filepath.Join(root, name)); err != nil {
		return fmt.Errorf("%w: %s/%s: %v", errProbeConsole, root, name, err)
	}
	return nil
}
