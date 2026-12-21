package tests

import (
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
)

// TestStatusQuietFalsePrintsTheReport: -quiet=false is a valid boolean form and
// must not be refused as an unknown flag or suppress the report.
func TestStatusQuietFalsePrintsTheReport(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "status", "-quiet=false",
		"-backend=fake", "-chroot-base", t.TempDir())
	if code != options.ExitOK {
		t.Fatalf("status -quiet=false exited %d, want 0 (stderr %q)", code, stderr)
	}
	if stdout == "" {
		t.Fatal("status -quiet=false printed nothing; quiet=false must print the report")
	}
	if strings.Contains(stderr, "flag provided but not defined") {
		t.Errorf("status -quiet=false was refused as an unknown flag: %q", stderr)
	}
}

// TestStatusTokenFileValueIsNotQuiet: `-token-file -quiet` makes "-quiet" the
// token-file's value, not status's quiet switch.
func TestStatusTokenFileValueIsNotQuiet(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "status", "-token-file", "-quiet",
		"-chroot-base", t.TempDir())
	if code == options.ExitUsage {
		t.Fatalf("status -token-file -quiet was a usage error: %q", stderr)
	}
	if stdout == "" {
		t.Errorf("status -token-file -quiet was treated as quiet (stdout empty): code=%d stderr=%q",
			code, stderr)
	}
}

// TestStatusQuietAfterConfigStillSuppressesTheReport: -config before -quiet
// keeps working now that takeQuiet walks the argv.
func TestStatusQuietAfterConfigStillSuppressesTheReport(t *testing.T) {
	path := configFile(t, "backend = \"fake\"\n")
	code, stdout, stderr := cli(t, nil, "status", "-config", path, "-quiet")
	if code != options.ExitOK {
		t.Fatalf("status -config PATH -quiet exited %d, want 0 (stderr %q)", code, stderr)
	}
	if stdout != "" {
		t.Errorf("status -config PATH -quiet printed to stdout: %q", stdout)
	}
}

// TestStatusQuietAfterDoubleDashIsPositional: after --, -quiet is an argument,
// not the flag; status takes no positionals, so it is a usage error.
func TestStatusQuietAfterDoubleDashIsPositional(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "status", "--", "-quiet")
	if code != options.ExitUsage {
		t.Fatalf("status -- -quiet exited %d, want %d (stdout %q stderr %q)",
			code, options.ExitUsage, stdout, stderr)
	}
	if !strings.Contains(stderr, "unexpected argument") {
		t.Errorf("status -- -quiet did not report the unexpected positional: %q", stderr)
	}
	if stdout != "" {
		t.Errorf("status -- -quiet printed a report instead of refusing: %q", stdout)
	}
}
