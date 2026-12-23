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

// TestStatusCapacityRowIsTerseWhenUnconfigured: capacity 0 prints the short
// `0 (uncapped)` fact, not a sentence. A derived number would be indistinguishable
// from a real limit once the report is pasted into a bug report.
//
// MUTATION: print a derived capacity (e.g. from available memory) when the flag is
// absent -> red, the row stops saying uncapped.
func TestStatusCapacityRowIsTerseWhenUnconfigured(t *testing.T) {
	out, _ := runStatus(t, "-chroot-base", t.TempDir())
	row, ok := findRow(out, "capacity")
	if !ok {
		t.Fatalf("the report has no capacity row:\n%s", out)
	}
	if !strings.Contains(row, "0 (uncapped)") {
		t.Errorf("the capacity row is %q, want the terse fact 0 (uncapped)", row)
	}
	if strings.Contains(row, "nothing is sized against the host") {
		t.Errorf("the unconfigured capacity row narrates instead of stating a fact: %q", row)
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

// TestStatusNofileSaysNoHeadroomWasComputedWhenUnconfigured: the NEW contract —
// with no capacity the nofile row is not printed at all. The absence itself says
// no headroom was computed; printing a fourth sentence restating "capacity is
// unconfigured" is the clutter this format removes.
//
// MUTATION: print the nofile row unconditionally -> red, the row appears.
func TestStatusNofileSaysNoHeadroomWasComputedWhenUnconfigured(t *testing.T) {
	out, _ := runStatus(t, "-chroot-base", t.TempDir())
	if row, ok := findRow(out, "nofile"); ok {
		t.Errorf("the unconfigured report printed a nofile row %q; it must be absent:\n%s", row, out)
	}
}

// TestStatusBindingSaysUnknownWhenUnconfigured: the NEW contract — without a
// capacity there is no binding row to print; the report must not restate
// "capacity unconfigured" as a fourth sentence.
//
// MUTATION: print the binding row unconditionally -> red, the row appears.
func TestStatusBindingSaysUnknownWhenUnconfigured(t *testing.T) {
	out, _ := runStatus(t, "-chroot-base", t.TempDir())
	if row, ok := findRow(out, "binding"); ok {
		t.Errorf("the unconfigured report printed a binding row %q; it must be absent:\n%s", row, out)
	}
}

// TestStatusDensitySubrowsAreIndentedUnderCapacity: when capacity IS configured,
// the three derived rows are printed one level deeper than Capacity.
func TestStatusDensitySubrowsAreIndentedUnderCapacity(t *testing.T) {
	out, _ := runStatus(t, "-chroot-base", t.TempDir(), "-max-sandboxes", "4")
	capLine, ok := findRow(out, "capacity")
	if !ok {
		t.Fatalf("the report has no capacity row:\n%s", out)
	}
	if strings.HasPrefix(capLine, "  ") {
		t.Errorf("the capacity row is indented as a sub-row: %q", capLine)
	}
	for _, label := range []string{"nofile", "memory", "binding"} {
		line, ok := findRow(out, label)
		if !ok {
			t.Errorf("the configured report has no %s row:\n%s", label, out)
			continue
		}
		if !strings.HasPrefix(line, "  ") {
			t.Errorf("the %s row %q is not indented one level deeper under Capacity", label, line)
		}
	}
}

// TestStatusVerboseRestoresLongFormDetail: --verbose brings back the full
// explanation for anyone who wants it, while keeping the Key: value layout.
func TestStatusVerboseRestoresLongFormDetail(t *testing.T) {
	out, _ := runStatus(t, "-chroot-base", t.TempDir(), "--verbose")
	if !strings.HasPrefix(out, "Server:\n") {
		t.Errorf("--verbose did not keep the Server: section header:\n%s", out)
	}
	for _, want := range []string{
		"nothing is sized against the host",
		"no headroom computed",
		"not read (capacity unconfigured)",
		"unknown: capacity unconfigured",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("--verbose output is missing the long-form detail %q:\n%s", want, out)
		}
	}
}

// findRow returns the report line whose first column equals label, ignoring the
// conventional trailing colon and case.
func findRow(out, label string) (string, bool) {
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		got := strings.ToLower(strings.TrimSuffix(fields[0], ":"))
		if got == strings.ToLower(label) {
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
