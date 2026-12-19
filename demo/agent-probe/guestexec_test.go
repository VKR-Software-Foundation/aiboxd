package main

import (
	"strings"
	"testing"
)

// The live failure: three ping invocations printed only their header line, and
// no `--- statistics ---`. A genuinely failing busybox ping prints that summary
// on stdout plus "ping: ..." on stderr. The probe discarded stderr, so the
// error text -- and the exit status -- were thrown away. Every guest command
// now goes through execScript, which merges 2>&1 and prints `$ <cmd> (exit N)`.
func TestExecScriptMergesStderrAndRecordsExit(t *testing.T) {
	script := execScript([]string{"ping -c 2 -W 2 10.0.0.1", "ip neigh show 10.0.0.1"})

	// Both commands must run with stderr merged, the same way the interface
	// dump does it.
	if !strings.Contains(script, "ping -c 2 -W 2 10.0.0.1 2>&1") {
		t.Errorf("exec script does not merge stderr for ping: %q", script)
	}
	// The label line the formatter looks for must be emitted for the command.
	if !strings.Contains(script, `printf '$ %s  (exit %s)\n' "ping -c 2 -W 2 10.0.0.1" "$?"`) {
		t.Errorf("exec script does not label ping with its exit status: %q", script)
	}
	// Nothing may abort the block: a failing command must not hide the next.
	if strings.Contains(script, "set -e") || strings.Contains(script, " && ") {
		t.Errorf("exec script must run every command regardless of earlier failures: %q", script)
	}
	if !strings.HasSuffix(script, "true\n") {
		t.Errorf("exec script must end with `true` so the shell exits 0: %q", script)
	}
}

// A timeout must be visible in the output, not invisible. The brief's symptom --
// header only, no statistics -- is exactly what a killed ping looks like, and
// nothing distinguished it from a completed one.
func TestFormatGuestExecTimeoutIsNamed(t *testing.T) {
	got := formatGuestExec("ping -c 2 -W 2 10.0.0.1", guestExecOutput{}, true, 0)
	if !strings.Contains(got, "(killed: timeout)") {
		t.Fatalf("timeout output = %q, want the term (killed: timeout)", got)
	}
	if !strings.Contains(got, "M5 $ ping -c 2 -W 2 10.0.0.1") {
		t.Fatalf("timeout output = %q, want it under the M5 $ <cmd> label", got)
	}
}

// A command that exited on its own reports its own status, and stdout and
// stderr must both be visible under distinct labels.
func TestFormatGuestExecSeparatesStreams(t *testing.T) {
	got := formatGuestExec("ping -c 2 -W 2 10.0.0.1",
		guestExecOutput{stdout: "PING 10.0.0.1 (10.0.0.1): 56 data bytes\n", stderr: "ping: permission denied\n"},
		false, 1)

	for _, want := range []string{
		"M5 $ ping -c 2 -W 2 10.0.0.1  (exit 1)",
		"PING 10.0.0.1",
		"stderr: ping: permission denied",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output %q is missing %q", got, want)
		}
	}
	if strings.Contains(got, "killed") {
		t.Errorf("a normal exit must not be reported as killed: %q", got)
	}
}

// An empty answer must say so rather than looking like the probe never ran it.
func TestFormatGuestExecEmptyIsMarked(t *testing.T) {
	got := formatGuestExec("ip neigh show 10.0.0.1", guestExecOutput{}, false, 0)
	if !strings.Contains(got, "(exit 0)") {
		t.Errorf("output %q lost the exit status", got)
	}
	if !strings.Contains(got, "<no output>") {
		t.Errorf("output %q should mark the empty answer explicitly", got)
	}
}

// A timeout is not a verdict: the old code turned "I could not finish" into a
// silent skip. The verdict parser must treat only positive evidence as PASS.
func TestProbeSucceededRequiresPositiveEvidence(t *testing.T) {
	if probeSucceeded("<no output>\n") {
		t.Fatal("an empty answer must never be read as reachable")
	}
	if probeSucceeded("PING 10.0.0.1 (10.0.0.1): 56 data bytes\n") {
		t.Fatal("a header-only ping must never be read as reachable")
	}
}
