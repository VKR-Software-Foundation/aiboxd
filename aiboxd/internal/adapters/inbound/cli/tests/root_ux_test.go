package tests

import (
	"bytes"
	"strings"
	"testing"

	rootcli "aiboxd/internal/adapters/inbound/cli"
	"aiboxd/internal/adapters/inbound/cli/options"
)

// TestUnknownCommandSuggestsNearestCommand pins the typo hint on an unknown
// top-level command: the nearest command is offered, a far-away word gets no
// suggestion, and every case stays a usage error (exit 2, stderr, empty stdout).
func TestUnknownCommandSuggestsNearestCommand(t *testing.T) {
	cases := []struct {
		input string
		want  string // empty means no suggestion block
	}{
		{input: "star", want: "start"},
		{input: "lits", want: "list"},
		{input: "inspct", want: "inspect"},
		{input: "wobble", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			code, stdout, stderr := cli(t, nil, tc.input)
			if code != 2 {
				t.Fatalf("%s exited %d, want 2 (stderr %q)", tc.input, code, stderr)
			}
			if stdout != "" {
				t.Errorf("%s printed to stdout: %q", tc.input, stdout)
			}
			if !strings.Contains(stderr, "SYNOPSIS") {
				t.Errorf("%s refusal does not print the usage text: %q", tc.input, stderr)
			}
			if tc.want == "" {
				if strings.Contains(stderr, "Did you mean this?") {
					t.Errorf("%s got a suggestion block: %q", tc.input, stderr)
				}
				return
			}
			if !strings.Contains(stderr, "Did you mean this?") {
				t.Errorf("%s refusal carries no suggestion: %q", tc.input, stderr)
			}
			if !strings.Contains(stderr, "\t"+tc.want+"\n") {
				t.Errorf("%s suggestion does not include %q: %q", tc.input, tc.want, stderr)
			}
		})
	}
}

// TestHiddenAliasesReachCanonicalPages pins that the hidden aliases resolve to
// the canonical command's page in every help form, and are not dispatched as
// separate commands.
func TestHiddenAliasesReachCanonicalPages(t *testing.T) {
	cases := []struct {
		alias     []string
		canonical []string
	}{
		{alias: []string{"ps", "-h"}, canonical: []string{"list", "-h"}},
		{alias: []string{"-h", "ps"}, canonical: []string{"-h", "list"}},
		{alias: []string{"help", "ps"}, canonical: []string{"help", "list"}},
		{alias: []string{"inspect", "-h"}, canonical: []string{"get", "-h"}},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.alias, " "), func(t *testing.T) {
			codeA, stdoutA, stderrA := cli(t, nil, tc.alias...)
			if codeA != 0 || stderrA != "" {
				t.Fatalf("%v exited %d with stderr %q, want 0 and empty", tc.alias, codeA, stderrA)
			}
			codeB, stdoutB, stderrB := cli(t, nil, tc.canonical...)
			if codeB != 0 || stderrB != "" {
				t.Fatalf("%v exited %d with stderr %q, want 0 and empty", tc.canonical, codeB, stderrB)
			}
			if strings.TrimSpace(stdoutA) == "" {
				t.Errorf("%v printed an empty page", tc.alias)
			}
			if stdoutA != stdoutB {
				t.Errorf("%v and %v printed different pages", tc.alias, tc.canonical)
			}
		})
	}
}

// TestHiddenAliasesAreNotListedInRootHelp pins that the aliases stay hidden:
// they are dispatch shorthands, not commands the root page advertises.
func TestHiddenAliasesAreNotListedInRootHelp(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "help")
	if code != 0 || stderr != "" {
		t.Fatalf("help exited %d with stderr %q, want 0 and empty", code, stderr)
	}
	cmds := sectionBody(t, stdout, "COMMANDS")
	for _, alias := range []string{"ps", "inspect"} {
		if strings.Contains(cmds, " "+alias+" ") {
			t.Errorf("root COMMANDS lists hidden alias %q:\n%s", alias, cmds)
		}
		if _, ok := rootcli.Commands[alias]; ok {
			t.Errorf("rootcli.Commands exposes hidden alias %q", alias)
		}
	}
}

// TestRootCommandsDistinguishSandboxDevFromDaemonSandbox pins that the two
// groups are told apart on the page where an operator chooses between them.
func TestRootCommandsDistinguishSandboxDevFromDaemonSandbox(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "help")
	if code != 0 || stderr != "" {
		t.Fatalf("help exited %d with stderr %q, want 0 and empty", code, stderr)
	}
	cmds := sectionBody(t, stdout, "COMMANDS")
	var devRow, daemonRow string
	for _, line := range strings.Split(cmds, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "sandbox-dev ") {
			devRow = line
		}
		if strings.HasPrefix(trimmed, "sandbox ") {
			daemonRow = line
		}
	}
	if devRow == "" {
		t.Fatalf("COMMANDS has no sandbox-dev row:\n%s", cmds)
	}
	if daemonRow == "" {
		t.Fatalf("COMMANDS has no sandbox row:\n%s", cmds)
	}
	if !strings.Contains(devRow, "[fake, in-process]") {
		t.Errorf("sandbox-dev row does not mark it fake/in-process: %q", devRow)
	}
	if !strings.Contains(daemonRow, "running daemon") {
		t.Errorf("sandbox row does not say it drives the running daemon: %q", daemonRow)
	}
	desc := strings.Join(strings.Fields(sectionBody(t, stdout, "DESCRIPTION")), " ")
	if !strings.Contains(desc, "not the daemon path") {
		t.Errorf("DESCRIPTION does not warn that sandbox-dev is not the daemon path:\n%s", desc)
	}
}

// TestSandboxDevGroupHelpCarriesInProcessTag pins the group page's own
// DESCRIPTION: `aiboxd sandbox-dev -h` must say it is fake/in-process on stdout.
func TestSandboxDevGroupHelpCarriesInProcessTag(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "sandbox-dev", "-h")
	if code != 0 || stderr != "" {
		t.Fatalf("sandbox-dev -h exited %d with stderr %q, want 0 and empty", code, stderr)
	}
	if !strings.Contains(stdout, "[fake, in-process]") {
		t.Errorf("sandbox-dev -h stdout does not contain [fake, in-process]:\n%s", stdout)
	}
}

// TestBareInvocationPrintsAllCommands pins that the bare binary is a help
// request on stdout, listing the whole dispatch table and help.
func TestBareInvocationPrintsAllCommands(t *testing.T) {
	code, stdout, stderr := cli(t, nil)
	if code != 0 {
		t.Fatalf("bare aiboxd exited %d, want 0 (stderr %q)", code, stderr)
	}
	if stderr != "" {
		t.Errorf("bare aiboxd wrote to stderr: %q", stderr)
	}
	if !strings.Contains(stdout, "COMMANDS") {
		t.Errorf("bare aiboxd printed no COMMANDS section:\n%s", stdout)
	}
	cmds := sectionBody(t, stdout, "COMMANDS")
	for name := range rootcli.Commands {
		if !strings.Contains(cmds, " "+name+" ") {
			t.Errorf("bare aiboxd COMMANDS does not list %q:\n%s", name, cmds)
		}
	}
	if !strings.Contains(cmds, " help ") {
		t.Errorf("bare aiboxd COMMANDS does not list help:\n%s", cmds)
	}
}

// TestOptionsUsageErrorPrintsAllCommands pins that the usage refusal prints the
// same full command table the root page does. It imports rootcli so the init
// table is wired.
func TestOptionsUsageErrorPrintsAllCommands(t *testing.T) {
	var buf bytes.Buffer
	code := options.UsageError(&buf, "", "")
	if code != 2 {
		t.Fatalf("UsageError exit code = %d, want 2", code)
	}
	got := buf.String()
	if !strings.Contains(got, "COMMANDS") {
		t.Errorf("UsageError printed no COMMANDS section:\n%s", got)
	}
	cmds := sectionBody(t, got, "COMMANDS")
	for name := range rootcli.Commands {
		if !strings.Contains(cmds, " "+name+" ") {
			t.Errorf("UsageError COMMANDS does not list %q:\n%s", name, cmds)
		}
	}
}

// TestConfigFlagDescriptionMatchesAcceptedPlacement pins the -config wording
// against where the parser actually accepts the flag.
func TestConfigFlagDescriptionMatchesAcceptedPlacement(t *testing.T) {
	code, root, stderr := cli(t, nil, "help")
	if code != 0 || stderr != "" {
		t.Fatalf("help exited %d with stderr %q, want 0 and empty", code, stderr)
	}
	if !strings.Contains(root, "before or after the command") {
		t.Errorf("root help does not document -config as before or after the command:\n%s", root)
	}
	if strings.Contains(root, "precedes the command") {
		t.Errorf("root help still claims -config precedes the command:\n%s", root)
	}

	code, devGroup, stderr := cli(t, nil, "sandbox-dev", "-h")
	if code != 0 || stderr != "" {
		t.Fatalf("sandbox-dev -h exited %d with stderr %q, want 0 and empty", code, stderr)
	}
	if !strings.Contains(devGroup, "either side of the verb") {
		t.Errorf("sandbox-dev group page does not document -config as either side of the verb:\n%s", devGroup)
	}
	if strings.Contains(devGroup, "precedes") {
		t.Errorf("sandbox-dev group page still claims a position the parser does not enforce:\n%s", devGroup)
	}

	code, daemonGroup, stderr := cli(t, nil, "sandbox", "-h")
	if code != 0 || stderr != "" {
		t.Fatalf("sandbox -h exited %d with stderr %q, want 0 and empty", code, stderr)
	}
	if !strings.Contains(daemonGroup, "before or after the command") {
		t.Errorf("sandbox group page does not document -config as before or after the command:\n%s", daemonGroup)
	}
	if strings.Contains(daemonGroup, "precedes") {
		t.Errorf("sandbox group page still claims a position the parser does not enforce:\n%s", daemonGroup)
	}
}
