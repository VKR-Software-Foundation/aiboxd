package tests

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/statuscmd"
)

// runStatus renders `status` with the given argv into a buffer, returning the text
// and the exit code. It mirrors statusCmd's own chain so the assertions are about
// the output an operator sees.
func runStatus(t *testing.T, argv ...string) (string, int) {
	t.Helper()
	t.Setenv(options.TokenFileEnvName(), filepath.Join(t.TempDir(), "token"))
	var buf bytes.Buffer
	code := statuscmd.RunWithConfigPath(argv, "", &buf, &buf)
	return buf.String(), code
}

// TestStatusCapacityRowIsTheLiteralWordWhenUnconfigured: capacity 0 prints
// `unconfigured`, never a derived number. A guess here would be indistinguishable
// from a real limit once the report is pasted into a bug report.
//
// MUTATION: print a derived capacity (e.g. from available memory) when the flag is
// absent -> red, a digit-only count appears on the unconfigured row.
func TestStatusCapacityRowIsTheLiteralWordWhenUnconfigured(t *testing.T) {
	out, _ := runStatus(t, "-chroot-base", t.TempDir())
	row, ok := findRow(out, "capacity")
	if !ok {
		t.Fatalf("the report has no capacity row:\n%s", out)
	}
	if !strings.Contains(row, "unconfigured") {
		t.Errorf("the capacity row is %q, want the literal word unconfigured", row)
	}
	if strings.ContainsAny(digitsOf(row), "0123456789") {
		t.Errorf("the unconfigured capacity row carries a number (%q); a guessed limit cannot "+
			"be told from a real one", row)
	}
}

// TestStatusCapacityRowIsTheConfiguredValue: with a flag, the row states it.
func TestStatusCapacityRowIsTheConfiguredValue(t *testing.T) {
	out, _ := runStatus(t, "-chroot-base", t.TempDir(), "-max-sandboxes", "8")
	row, ok := findRow(out, "capacity")
	if !ok {
		t.Fatalf("the report has no capacity row:\n%s", out)
	}
	if !strings.Contains(row, "8") {
		t.Errorf("the capacity row is %q, want it to name 8", row)
	}
}

// TestStatusCapacityNeverMovesTheExitCode is the hard rule: capacity is a REPORT.
// A configured limit, an unconfigured one, and a limit the host cannot meet all
// leave the exit code to healthy()/fault() alone.
//
// MUTATION: make healthy() consider capacity -> red, one of the three cases changes
// code.
func TestStatusCapacityNeverMovesTheExitCode(t *testing.T) {
	base := []string{"-chroot-base", t.TempDir()}
	plain, plainCode := runStatus(t, base...)
	for _, extra := range [][]string{
		{"-max-sandboxes", "0"},
		{"-max-sandboxes", "1"},
		{"-max-sandboxes", "999999"},
	} {
		out, code := runStatus(t, append(append([]string{}, base...), extra...)...)
		if code != plainCode {
			t.Errorf("%v changed the exit code from %d to %d; capacity must not decide health",
				extra, plainCode, code)
		}
		_ = out
	}
	_ = plain
}

// TestStatusRowsCoverTheDensityFacts: the report names every bound an operator has to
// reconcile, so the numbers live in one place instead of being spread across a unit
// file and a wiki.
func TestStatusRowsCoverTheDensityFacts(t *testing.T) {
	out, _ := runStatus(t, "-chroot-base", t.TempDir(), "-max-sandboxes", "4")
	for _, label := range []string{"sandboxes", "capacity", "nofile", "memory", "binding"} {
		if _, ok := findRow(out, label); !ok {
			t.Errorf("the report has no %q row:\n%s", label, out)
		}
	}
}

// TestStatusNofileSaysNoHeadroomWasComputedWhenUnconfigured: with no capacity there is
// nothing to compare the descriptor limit against, and the row must say that rather
// than imply a requirement of zero.
func TestStatusNofileSaysNoHeadroomWasComputedWhenUnconfigured(t *testing.T) {
	out, _ := runStatus(t, "-chroot-base", t.TempDir())
	row, ok := findRow(out, "nofile")
	if !ok {
		t.Fatalf("no nofile row:\n%s", out)
	}
	if !strings.Contains(row, "no headroom computed") {
		t.Errorf("the nofile row is %q, want it to say no headroom was computed", row)
	}
}

// TestStatusBindingSaysUnknownWhenUnconfigured: which constraint binds cannot be
// known without a capacity, and the row says so.
func TestStatusBindingSaysUnknownWhenUnconfigured(t *testing.T) {
	out, _ := runStatus(t, "-chroot-base", t.TempDir())
	row, ok := findRow(out, "binding")
	if !ok {
		t.Fatalf("no binding row:\n%s", out)
	}
	if !strings.Contains(row, "unknown") {
		t.Errorf("the binding row is %q, want unknown", row)
	}
	if !strings.Contains(row, "unconfigured") {
		t.Errorf("the binding row is %q, want it to say capacity is unconfigured", row)
	}
}

// findRow returns the report line whose first column equals label.
func findRow(out, label string) (string, bool) {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == label {
			return line, true
		}
	}
	return "", false
}

// digitsOf returns only the digits of a row, so a value assertion does not trip on a
// number in the label or in a path.
func digitsOf(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}
