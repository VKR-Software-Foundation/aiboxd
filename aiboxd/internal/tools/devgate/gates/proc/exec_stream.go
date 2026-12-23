package proc

import (
	"errors"
	"io"
	"os/exec"
)

// newCmd is the process seam: a test replaces it to record argv instead of
// running anything. It is a variable rather than a parameter because a gate
// spawns dozens of processes through several layers, and threading a spawner
// through every one of them would put the seam in the recipes' signatures.
var newCmd = exec.Command

// SetCommand rewires every process this package starts, and returns a restore
// function a test defers with `defer devgate.SetCommand(fake)()`.
//
// It is exported for the tests and for nothing else: the recipes are asserted
// by intercepting the spawn rather than by running a build, which is what keeps
// the argv check deterministic and offline.
func SetCommand(fn func(name string, arg ...string) *exec.Cmd) func() {
	prev := newCmd
	newCmd = fn
	return func() { newCmd = prev }
}

// runStreamed runs cmd with its stdout and stderr going straight to the
// caller's writers and returns the process exit code.
//
// IT DOES NOT BUFFER, on purpose: a gate's whole job is to show the operator
// what failed, and a suite that streams a megabyte before anyone sees it is
// worth less than one that prints as it goes. The exit code is the process's
// own when it exits non-zero, 1 when it could not be started at all.
func runStreamed(cmd *exec.Cmd, stdout, stderr io.Writer) (int, error) {
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	return 1, err
}

// run is runStreamed on a fresh process built from newCmd.
func run(dir string, stdout, stderr io.Writer, name string, args ...string) (int, error) {
	cmd := newCmd(name, args...)
	cmd.Dir = dir
	return runStreamed(cmd, stdout, stderr)
}

// Run is run for the gates subpackage, which drives the same processes through
// the same spawn seam.
func Run(dir string, stdout, stderr io.Writer, name string, args ...string) (int, error) {
	return run(dir, stdout, stderr, name, args...)
}

// RunStreamed is runStreamed for callers outside this package, which is the
// tests: the exit-code contract is the one thing worth proving against a real
// process rather than a fake.
func RunStreamed(cmd *exec.Cmd, stdout, stderr io.Writer) (int, error) {
	return runStreamed(cmd, stdout, stderr)
}

// Command builds a process through the spawn seam, so a caller in a subpackage
// is intercepted by the same test wiring as this package.
func Command(name string, args ...string) *exec.Cmd { return newCmd(name, args...) }
