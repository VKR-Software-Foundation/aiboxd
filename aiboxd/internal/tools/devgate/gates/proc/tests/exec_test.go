package tests

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"

	"aiboxd/internal/tools/devgate/gates/proc"
)

// TestRunStreamedReturnsExitCodeAndStreamsOutput drives a real /bin/sh: the exit
// code the process chose must come back unchanged, and what it printed must
// reach the caller's writer as it went.
//
// It is written against the process, not a fake, because the thing being proved
// is that an ExitError becomes a CODE rather than an error — the seam the whole
// gate depends on to report "this step failed" instead of "the gate broke".
func TestRunStreamedReturnsExitCodeAndStreamsOutput(t *testing.T) {
	var out, errOut bytes.Buffer
	code, err := proc.RunStreamed(exec.Command("/bin/sh", "-c", "echo hi; exit 7"), &out, &errOut)
	if err != nil {
		t.Fatalf("RunStreamed() error: %v", err)
	}
	if code != 7 {
		t.Errorf("RunStreamed() = %d, want 7", code)
	}
	if got := strings.TrimSpace(out.String()); got != "hi" {
		t.Errorf("stdout = %q, want %q", got, "hi")
	}
}

// TestRunStreamedReportsZeroOnSuccess pins the other direction: a process that
// exits 0 yields (0, nil), so a caller's `if code != 0` is the only failure test.
func TestRunStreamedReportsZeroOnSuccess(t *testing.T) {
	var out, errOut bytes.Buffer
	code, err := proc.RunStreamed(exec.Command("/bin/sh", "-c", "exit 0"), &out, &errOut)
	if err != nil {
		t.Fatalf("RunStreamed() error: %v", err)
	}
	if code != 0 {
		t.Errorf("RunStreamed() = %d, want 0", code)
	}
}

// TestRunStreamedSurfacesStderrSeparately pins that the two writers stay two:
// a gate that merged them could not let a caller keep stdout for a report.
func TestRunStreamedSurfacesStderrSeparately(t *testing.T) {
	var out, errOut bytes.Buffer
	code, err := proc.RunStreamed(exec.Command("/bin/sh", "-c", "echo out; echo err >&2; exit 3"), &out, &errOut)
	if err != nil {
		t.Fatalf("RunStreamed() error: %v", err)
	}
	if code != 3 {
		t.Errorf("RunStreamed() = %d, want 3", code)
	}
	if strings.TrimSpace(out.String()) != "out" {
		t.Errorf("stdout = %q, want %q", out.String(), "out")
	}
	if strings.TrimSpace(errOut.String()) != "err" {
		t.Errorf("stderr = %q, want %q", errOut.String(), "err")
	}
}

// TestRunStreamedReportsStartFailureAsOne is the seam's other error path: a
// binary that does not exist cannot report an exit code, so 1 stands in for
// "could not run", and err is not nil so the caller can say why.
func TestRunStreamedReportsStartFailureAsOne(t *testing.T) {
	var out, errOut bytes.Buffer
	code, err := proc.RunStreamed(exec.Command("/nonexistent/aiboxd-dev-gate-probe"), &out, &errOut)
	if err == nil {
		t.Fatalf("RunStreamed() error = nil, want a start failure")
	}
	if code != 1 {
		t.Errorf("RunStreamed() = %d, want 1", code)
	}
}
