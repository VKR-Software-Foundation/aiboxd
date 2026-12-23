package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A root-level help token before a group name must reach the group as a help
// request, not be discarded: `aiboxd -h assets clean -all` must print a page and
// delete nothing, never execute `assets clean -all`.

// TestRootHelpBeforeAssetsCleanDoesNotClean pins that the help token is
// forwarded so `-h assets clean -all` prints clean's page and leaves the tree
// untouched.
func TestRootHelpBeforeAssetsCleanDoesNotClean(t *testing.T) {
	dir := t.TempDir()
	sentinel := filepath.Join(dir, "kata", "p1.erofs")
	if err := os.MkdirAll(filepath.Dir(sentinel), 0o755); err != nil {
		t.Fatalf("mkdir sentinel dir: %v", err)
	}
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}

	code, stdout, stderr := cli(t, nil, "-h", "assets", "clean", "-all", "-dir", dir)
	if code != 0 {
		t.Fatalf("-h assets clean -all exited %d, want 0 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stdout, "aiboxd assets clean") || !strings.Contains(stdout, "OPTIONS") {
		t.Errorf("output is not clean's help page:\n%s", stdout)
	}
	if stderr != "" {
		t.Errorf("-h assets clean -all wrote to stderr: %q", stderr)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("assets clean -all executed and removed %s: %v", sentinel, err)
	}
}

// TestRootHelpBeforeAssetsFetchDoesNotFetch pins that `-h assets fetch` prints
// fetch's page and runs no fetch (dry-run would print a plan if it dispatched).
func TestRootHelpBeforeAssetsFetchDoesNotFetch(t *testing.T) {
	dir := t.TempDir()
	code, stdout, stderr := cli(t, nil, "-h", "assets", "fetch", "-dry-run", "-dir", dir)
	if code != 0 {
		t.Fatalf("-h assets fetch exited %d, want 0 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stdout, "aiboxd assets fetch") || !strings.Contains(stdout, "OPTIONS") {
		t.Errorf("output is not fetch's help page:\n%s", stdout)
	}
	if strings.Contains(stdout, "dry run:") {
		t.Errorf("fetch was dispatched despite -h:\n%s", stdout)
	}
	if stderr != "" {
		t.Errorf("-h assets fetch wrote to stderr: %q", stderr)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("fetch wrote into %s despite -h: %v", dir, entries)
	}
}

// TestRootHelpBeforeSandboxCreateDoesNotDispatch pins that `-h sandbox-dev create`
// prints create's page and never dispatches the verb: with -backend=real a
// dispatch would refuse with exit 1, while help wins and exits 0.
func TestRootHelpBeforeSandboxCreateDoesNotDispatch(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "-h", "sandbox-dev", "create", "-backend=real")
	if code != 0 {
		t.Fatalf("-h sandbox-dev create exited %d, want 0 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stdout, "aiboxd sandbox-dev create") || !strings.Contains(stdout, "OPTIONS") {
		t.Errorf("output is not create's help page:\n%s", stdout)
	}
	if stderr != "" {
		t.Errorf("-h sandbox-dev create wrote to stderr: %q", stderr)
	}
}

// TestRootHelpBeforeDaemonSandboxCreateDoesNotDial pins that `-h sandbox create`
// prints the daemon verb's page and never dials the address given beside it.
func TestRootHelpBeforeDaemonSandboxCreateDoesNotDial(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "-h", "sandbox", "create", "-http", "127.0.0.1:1")
	if code != 0 {
		t.Fatalf("-h sandbox create exited %d, want 0 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stdout, "aiboxd sandbox create") || !strings.Contains(stdout, "OPTIONS") {
		t.Errorf("output is not create's help page:\n%s", stdout)
	}
	if stderr != "" {
		t.Errorf("-h sandbox create wrote to stderr: %q", stderr)
	}
}

// TestHelpGroupVerbMatchesVerbHelp pins `help <group> <verb>` forwarding: the
// verb is not ignored, and the page is the same as `<group> <verb> -h`.
//
// MUTATION: print cmd.usage() for every `help <command>` -> red, because the
// group page is printed instead of the verb's.
func TestHelpGroupVerbMatchesVerbHelp(t *testing.T) {
	cases := []struct {
		help   []string
		direct []string
	}{
		{[]string{"help", "sandbox", "ls"}, []string{"sandbox", "ls", "-h"}},
		{[]string{"help", "sandbox", "create"}, []string{"sandbox", "create", "-h"}},
		{[]string{"help", "sandbox-dev", "create"}, []string{"sandbox-dev", "create", "-h"}},
		{[]string{"help", "sandbox-dev", "exec"}, []string{"sandbox-dev", "exec", "-h"}},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.help, " "), func(t *testing.T) {
			codeA, stdoutA, stderrA := cli(t, nil, tc.help...)
			if codeA != 0 || stderrA != "" {
				t.Fatalf("%v exited %d with stderr %q, want 0 and empty", tc.help, codeA, stderrA)
			}
			codeB, stdoutB, stderrB := cli(t, nil, tc.direct...)
			if codeB != 0 || stderrB != "" {
				t.Fatalf("%v exited %d with stderr %q, want 0 and empty", tc.direct, codeB, stderrB)
			}
			if strings.TrimSpace(stdoutA) == "" {
				t.Errorf("%v printed an empty page", tc.help)
			}
			if stdoutA != stdoutB {
				t.Errorf("%v and %v printed different pages", tc.help, tc.direct)
			}
		})
	}
}

// TestConfigVerbHelpIsNotSwallowedByTheDispatcher: `config` dispatches its own
// verbs (set|get|unset|keys), so the ROOT dispatcher must not answer
// `aiboxd config set -h` itself with the group page. That bug lives one level
// above configcmd.Run, so only a dispatch-level test catches it.
//
// MUTATION: drop `group: true` from config's dispatch-table entry → red, every
// verb's -h prints the group page.
func TestConfigVerbHelpIsNotSwallowedByTheDispatcher(t *testing.T) {
	for _, verb := range []string{"set", "get", "unset", "keys"} {
		t.Run(verb, func(t *testing.T) {
			code, stdout, stderr := cli(t, nil, "config", verb, "-h")
			if code != 0 || stderr != "" {
				t.Fatalf("config %s -h exited %d with stderr %q, want 0 and empty",
					verb, code, stderr)
			}
			if !strings.Contains(stdout, "aiboxd config "+verb+" -") {
				t.Errorf("config %s -h does not name the verb:\n%s", verb, stdout)
			}
		})
	}
	// And the bare page is still the whole command's.
	code, stdout, stderr := cli(t, nil, "config", "-h")
	if code != 0 || stderr != "" {
		t.Fatalf("config -h exited %d with stderr %q, want 0 and empty", code, stderr)
	}
	for _, want := range []string{"VERBS", "set", "get", "unset", "keys"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("config -h does not list %q:\n%s", want, stdout)
		}
	}
}

// TestHelpGroupStillPrintsGroupPage pins `help <group>` without a verb:
// forwarding only applies when a verb is named.
func TestHelpGroupStillPrintsGroupPage(t *testing.T) {
	for _, group := range []string{"sandbox", "sandbox-dev"} {
		t.Run(group, func(t *testing.T) {
			code, stdout, stderr := cli(t, nil, "help", group)
			if code != 0 || stderr != "" {
				t.Fatalf("help %s exited %d with stderr %q, want 0 and empty", group, code, stderr)
			}
			if !strings.Contains(stdout, "COMMANDS") {
				t.Errorf("help %s did not print the group page (no COMMANDS):\n%s", group, stdout)
			}
			codeG, stdoutG, stderrG := cli(t, nil, group, "-h")
			if codeG != 0 || stderrG != "" {
				t.Fatalf("%s -h exited %d with stderr %q, want 0 and empty", group, codeG, stderrG)
			}
			if stdout != stdoutG {
				t.Errorf("help %s and %s -h printed different pages", group, group)
			}
		})
	}
}

// TestHelpGroupVerbWithHelpFlag pins that an existing trailing help flag is
// not duplicated: `help <group> <verb> -h` forwards as `<group> <verb> -h`.
func TestHelpGroupVerbWithHelpFlag(t *testing.T) {
	cases := []struct {
		help   []string
		direct []string
	}{
		{[]string{"help", "sandbox", "ls", "-h"}, []string{"sandbox", "ls", "-h"}},
		{[]string{"help", "sandbox", "ls", "--help"}, []string{"sandbox", "ls", "-h"}},
		{[]string{"help", "sandbox-dev", "create", "-help"}, []string{"sandbox-dev", "create", "-h"}},
		{[]string{"help", "sandbox-dev", "exec", "-h"}, []string{"sandbox-dev", "exec", "-h"}},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.help, " "), func(t *testing.T) {
			codeA, stdoutA, stderrA := cli(t, nil, tc.help...)
			if codeA != 0 || stderrA != "" {
				t.Fatalf("%v exited %d with stderr %q, want 0 and empty", tc.help, codeA, stderrA)
			}
			codeB, stdoutB, stderrB := cli(t, nil, tc.direct...)
			if codeB != 0 || stderrB != "" {
				t.Fatalf("%v exited %d with stderr %q, want 0 and empty", tc.direct, codeB, stderrB)
			}
			if stdoutA != stdoutB {
				t.Errorf("%v and %v printed different pages", tc.help, tc.direct)
			}
		})
	}
}

// TestHelpGroupVerbIgnoresTrailingArgs pins that `help <group> <verb> ...`
// renders the verb's page while keeping -h immediately after the verb, so a
// positional, a `--` separator or a guest command can never execute.
func TestHelpGroupVerbIgnoresTrailingArgs(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		prefix string
	}{
		{
			name:   "sandbox exec with separator and guest command",
			args:   []string{"help", "sandbox", "exec", "sb-1", "--", "echo", "hi"},
			prefix: "aiboxd sandbox exec",
		},
		{
			name:   "sandbox-dev exec with separator and guest command",
			args:   []string{"help", "sandbox-dev", "exec", "sb-1", "--", "echo", "hi"},
			prefix: "aiboxd sandbox-dev exec",
		},
		{
			name:   "sandbox exec against an unreachable daemon never dials",
			args:   []string{"help", "sandbox", "exec", "-http", "127.0.0.1:1", "sb-1", "--", "echo", "hi"},
			prefix: "aiboxd sandbox exec",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := cli(t, nil, tc.args...)
			if code != 0 {
				t.Fatalf("%v exited %d, want 0 (stderr %q)", tc.args, code, stderr)
			}
			if !strings.Contains(stdout, tc.prefix) || !strings.Contains(stdout, "OPTIONS") {
				t.Errorf("%v did not print %q's page:\n%s", tc.args, tc.prefix, stdout)
			}
			if stderr != "" {
				t.Errorf("%v wrote to stderr: %q", tc.args, stderr)
			}
		})
	}

	t.Run("sandbox exec with positional only matches direct refusal", func(t *testing.T) {
		codeH, stdoutH, stderrH := cli(t, nil, "help", "sandbox", "exec", "sb-1")
		codeD, stdoutD, stderrD := cli(t, nil, "sandbox", "exec", "-h", "sb-1")
		if codeH != codeD || stdoutH != stdoutD || stderrH != stderrD {
			t.Errorf("help sandbox exec sb-1 = (%d, %q, %q), direct = (%d, %q, %q)",
				codeH, stdoutH, stderrH, codeD, stdoutD, stderrD)
		}
		if codeH != 2 || !strings.Contains(stderrH, "unexpected argument") {
			t.Errorf("help sandbox exec sb-1 = (%d, %q), want exit 2 unexpected argument", codeH, stderrH)
		}
	})

	t.Run("sandbox create with positional matches direct refusal", func(t *testing.T) {
		codeH, stdoutH, stderrH := cli(t, nil, "help", "sandbox", "create", "foo")
		codeD, stdoutD, stderrD := cli(t, nil, "sandbox", "create", "-h", "foo")
		if codeH != codeD || stdoutH != stdoutD || stderrH != stderrD {
			t.Errorf("help sandbox create foo = (%d, %q, %q), direct = (%d, %q, %q)",
				codeH, stdoutH, stderrH, codeD, stdoutD, stderrD)
		}
		if codeH != 2 || !strings.Contains(stderrH, "unexpected argument") {
			t.Errorf("help sandbox create foo = (%d, %q), want exit 2 unexpected argument", codeH, stderrH)
		}
	})
}

// TestHelpGroupVerbMatchesDirectInvocation pins parity between `help <group>
// <verb...>` and `<group> <verb> -h ...`: root flags and trailing arguments are
// preserved, with -h immediately after the verb.
func TestHelpGroupVerbMatchesDirectInvocation(t *testing.T) {
	badConfig := filepath.Join(t.TempDir(), "no-such-config.toml")
	cases := []struct {
		name    string
		help    []string
		direct  []string
		wantErr bool
	}{
		{
			name:    "root config is preserved",
			help:    []string{"-config", badConfig, "help", "sandbox", "ls"},
			direct:  []string{"-config", badConfig, "sandbox", "ls", "-h"},
			wantErr: true,
		},
		{
			name:    "trailing positional is rejected the same way",
			help:    []string{"help", "sandbox", "ls", "extra"},
			direct:  []string{"sandbox", "ls", "-h", "extra"},
			wantErr: true,
		},
		{
			name:    "sandbox create positional is rejected the same way",
			help:    []string{"help", "sandbox", "create", "foo"},
			direct:  []string{"sandbox", "create", "-h", "foo"},
			wantErr: true,
		},
		{
			name:   "double dash verb is forwarded",
			help:   []string{"help", "sandbox", "--", "ls"},
			direct: []string{"sandbox", "--", "ls", "-h"},
		},
		{
			name:   "sandbox exec with command prints page without dialing",
			help:   []string{"help", "sandbox", "exec", "sb-1", "--", "echo", "hi"},
			direct: []string{"sandbox", "exec", "-h", "sb-1", "--", "echo", "hi"},
		},
		{
			name:   "sandbox-dev exec does not dial",
			help:   []string{"help", "sandbox-dev", "exec", "sb-1", "--", "echo", "hi"},
			direct: []string{"sandbox-dev", "exec", "-h", "sb-1", "--", "echo", "hi"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			codeH, stdoutH, stderrH := cli(t, nil, tc.help...)
			codeD, stdoutD, stderrD := cli(t, nil, tc.direct...)
			if codeH != codeD || stdoutH != stdoutD || stderrH != stderrD {
				t.Errorf("%v = (%d, %q, %q)\n%v = (%d, %q, %q)",
					tc.help, codeH, stdoutH, stderrH,
					tc.direct, codeD, stdoutD, stderrD)
			}
			if tc.wantErr {
				if codeH == 0 || stderrH == "" {
					t.Errorf("%v exited %d with stderr %q, want a non-zero error", tc.help, codeH, stderrH)
				}
				return
			}
			if codeH != 0 || stderrH != "" {
				t.Errorf("%v exited %d with stderr %q, want 0 and empty", tc.help, codeH, stderrH)
			}
			if strings.TrimSpace(stdoutH) == "" {
				t.Errorf("%v printed an empty page", tc.help)
			}
		})
	}
}

// TestHelpGroupVerbWithTrailingFlag pins that a flag written after the verb
// does not turn `help <group> <verb> -q` into a parse error: the page is
// rendered for the verb.
func TestHelpGroupVerbWithTrailingFlag(t *testing.T) {
	cases := [][]string{
		{"help", "sandbox", "ls", "-q"},
		{"help", "sandbox", "create", "-image", "alpine:3.20"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stdout, stderr := cli(t, nil, args...)
			if code != 0 {
				t.Fatalf("%v exited %d, want 0 (stderr %q)", args, code, stderr)
			}
			want := "aiboxd " + args[1] + " " + args[2]
			if !strings.Contains(stdout, want) {
				t.Errorf("%v did not print %q's page:\n%s", args, want, stdout)
			}
			if stderr != "" {
				t.Errorf("%v wrote to stderr: %q", args, stderr)
			}
			if strings.Contains(stderr, "flag provided but not defined") {
				t.Errorf("%v reported an undefined flag: %q", args, stderr)
			}
		})
	}
}

// TestHelpGroupWithHelpFlagPrintsGroupPage pins `help <group> -h`: with no
// verb the group page is printed, not a dispatch error.
func TestHelpGroupWithHelpFlagPrintsGroupPage(t *testing.T) {
	for _, group := range []string{"sandbox", "sandbox-dev"} {
		for _, token := range []string{"-h", "--help", "-help"} {
			t.Run(group+" "+token, func(t *testing.T) {
				code, stdout, stderr := cli(t, nil, "help", group, token)
				if code != 0 || stderr != "" {
					t.Fatalf("help %s %s exited %d with stderr %q, want 0 and empty", group, token, code, stderr)
				}
				if !strings.Contains(stdout, "COMMANDS") {
					t.Errorf("help %s %s did not print the group page (no COMMANDS):\n%s", group, token, stdout)
				}
				codeG, stdoutG, stderrG := cli(t, nil, group, "-h")
				if codeG != 0 || stderrG != "" {
					t.Fatalf("%s -h exited %d with stderr %q, want 0 and empty", group, codeG, stderrG)
				}
				if stdout != stdoutG {
					t.Errorf("help %s %s and %s -h printed different pages", group, token, group)
				}
			})
		}
	}
}

// TestHelpUnknownCommandIsUsageWithoutSuggestions pins the unchanged refusal:
// an unknown `help <command>` is a usage error naming the command, with no
// nearest-command suggestions.
func TestHelpUnknownCommandIsUsageWithoutSuggestions(t *testing.T) {
	for _, name := range []string{"wobble", "star"} {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := cli(t, nil, "help", name)
			if code != 2 {
				t.Fatalf("help %s exited %d, want 2 (usage)", name, code)
			}
			if stdout != "" {
				t.Errorf("help %s printed to stdout: %q", name, stdout)
			}
			if !strings.Contains(stderr, "no such command") || !strings.Contains(stderr, name) {
				t.Errorf("help %s refusal does not name the unknown command: %q", name, stderr)
			}
			if strings.Contains(stderr, "Did you mean this?") {
				t.Errorf("help %s refusal carries suggestions: %q", name, stderr)
			}
		})
	}
}

// TestRootHelpBeforeGroupNameMatchesGroupHelp keeps the existing group-page
// behavior for `-h <group>` and `<group> -h`.
func TestRootHelpBeforeGroupNameMatchesGroupHelp(t *testing.T) {
	for _, group := range []string{"sandbox", "sandbox-dev", "assets", "fs", "sdk"} {
		t.Run(group, func(t *testing.T) {
			codeA, stdoutA, stderrA := cli(t, nil, "-h", group)
			if codeA != 0 || stderrA != "" {
				t.Fatalf("-h %s exited %d with stderr %q, want 0 and empty", group, codeA, stderrA)
			}
			codeB, stdoutB, stderrB := cli(t, nil, group, "-h")
			if codeB != 0 || stderrB != "" {
				t.Fatalf("%s -h exited %d with stderr %q, want 0 and empty", group, codeB, stderrB)
			}
			if stdoutA != stdoutB {
				t.Errorf("-h %s and %s -h printed different pages", group, group)
			}
			if !strings.Contains(stdoutA, "aiboxd "+group) {
				t.Errorf("group page does not name aiboxd %s:\n%s", group, stdoutA)
			}
		})
	}
}
