package tests

import (
	"bytes"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/devcmd"
)

// run drives the group in-process, the way the dispatcher does, and returns what
// an operator would see.
func run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := devcmd.Run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// assertNoVersionInjection fails when a help page still teaches the linker-based
// version stamping. The release version is embedded from versioncmd/VERSION
// since the single-source change, so any -X ...versioncmd.Version on a page is a
// second way to set a value that already has exactly one home.
func assertNoVersionInjection(t *testing.T, where, page string) {
	t.Helper()
	for _, injection := range []string{"-X ", "-X=", "versioncmd.Version"} {
		if strings.Contains(page, injection) {
			t.Errorf("%s still shows version injection (%q); the version is embedded:\n%s",
				where, injection, page)
		}
	}
}

// TestBareGroupPrintsThePage: `dev`, `-h`, `--help` and `help` all answer the
// GROUP page on stdout with exit 0. Help that was asked for is not an error.
func TestBareGroupPrintsThePage(t *testing.T) {
	for _, args := range [][]string{{}, {"-h"}, {"--help"}, {"help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stdout, stderr := run(t, args...)
			if code != 0 {
				t.Fatalf("dev %v exited %d, want 0 (stderr %q)", args, code, stderr)
			}
			if stderr != "" {
				t.Errorf("dev %v wrote to stderr: %q", args, stderr)
			}
			if !strings.Contains(stdout, "aiboxd dev") {
				t.Errorf("dev %v does not name the group:\n%s", args, stdout)
			}
			if !strings.Contains(stdout, "COMMANDS") {
				t.Errorf("dev %v printed no COMMANDS section:\n%s", args, stdout)
			}
			for _, verb := range devcmd.VerbNames() {
				if !strings.Contains(stdout, verb) {
					t.Errorf("the group page does not list the %q verb:\n%s", verb, stdout)
				}
			}
			// The -ldflags example is on the GROUP page (dev -h), and it shows
			// the flags the build actually wants now: symbol stripping. It must
			// not show the version stamping that the embedded VERSION file
			// replaced.
			if !strings.Contains(stdout, `-ldflags "-s -w"`) {
				t.Errorf("dev %v does not show the -ldflags \"-s -w\" example:\n%s", args, stdout)
			}
			assertNoVersionInjection(t, "dev "+strings.Join(args, " "), stdout)
		})
	}
}

// TestUnknownVerbIsUsage: a verb the group does not have is exit 2, names the
// verb, and prints the group page so the operator sees what does exist.
func TestUnknownVerbIsUsage(t *testing.T) {
	code, stdout, stderr := run(t, "nosuch")
	if code != 2 {
		t.Fatalf("dev nosuch exited %d, want 2", code)
	}
	if !strings.Contains(stderr, `no such dev verb "nosuch"`) {
		t.Errorf("the refusal does not name the verb: %q", stderr)
	}
	if !strings.Contains(stderr, "COMMANDS") {
		t.Errorf("the refusal does not print the group page: %q", stderr)
	}
	if stdout != "" {
		t.Errorf("a usage error wrote to stdout: %q", stdout)
	}
}

// TestCheckHelpAnswersForItself: `dev check -h` exits 0 and names `aiboxd dev
// check`, which is the assertion the root's help tests make for every command.
func TestCheckHelpAnswersForItself(t *testing.T) {
	for _, args := range [][]string{{"check", "-h"}, {"check", "--help"}, {"check", "-help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stdout, stderr := run(t, args...)
			if code != 0 {
				t.Fatalf("dev %v exited %d, want 0 (stderr %q)", args, code, stderr)
			}
			if !strings.Contains(stdout, "aiboxd dev check") {
				t.Errorf("dev %v does not name itself:\n%s", args, stdout)
			}
			if !strings.Contains(stdout, "-floor") {
				t.Errorf("the check page does not document -floor:\n%s", stdout)
			}
			if stderr != "" {
				t.Errorf("dev %v wrote to stderr: %q", args, stderr)
			}
		})
	}
}

// TestConformanceHelpAnswersForItself is the same contract for the other verb.
func TestConformanceHelpAnswersForItself(t *testing.T) {
	code, stdout, stderr := run(t, "conformance", "-h")
	if code != 0 {
		t.Fatalf("dev conformance -h exited %d, want 0 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stdout, "aiboxd dev conformance") {
		t.Errorf("dev conformance -h does not name itself:\n%s", stdout)
	}
	if !strings.Contains(stdout, "-ldflags") {
		t.Errorf("the conformance page does not document -ldflags:\n%s", stdout)
	}
	// The version is no longer stamped through the linker: it is embedded from
	// versioncmd/VERSION, so -ldflags is a pass-through for flags like -s -w and
	// nothing more. A page that still shows -X ...versioncmd.Version would be
	// teaching the build to stamp the version twice.
	assertNoVersionInjection(t, "dev conformance -h", stdout)
	if stderr != "" {
		t.Errorf("dev conformance -h wrote to stderr: %q", stderr)
	}
}

// TestUnknownFlagIsUsage pins the flag surface: an unknown flag is exit 2 and
// names the flag, so a typo is never mistaken for a gate failure.
func TestUnknownFlagIsUsage(t *testing.T) {
	for _, verb := range []string{"check", "conformance"} {
		t.Run(verb, func(t *testing.T) {
			code, _, stderr := run(t, verb, "-no-such-flag")
			if code != 2 {
				t.Fatalf("dev %s -no-such-flag exited %d, want 2", verb, code)
			}
			if !strings.Contains(stderr, "no-such-flag") {
				t.Errorf("the refusal does not name the flag: %q", stderr)
			}
		})
	}
}

// TestGroupPageListsBothVerbsWithTheirSummaries: the page's COMMANDS section and
// the verb table are the same set, so a verb cannot be dispatched and
// undocumented.
func TestGroupPageListsBothVerbsWithTheirSummaries(t *testing.T) {
	_, stdout, _ := run(t)
	for _, want := range []string{"check", "conformance", "fast local gate", "real @vercel/sandbox"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the group page does not mention %q:\n%s", want, stdout)
		}
	}
}
