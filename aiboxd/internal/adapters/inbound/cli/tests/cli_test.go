package tests

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	rootcli "aiboxd/internal/adapters/inbound/cli"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/versioncmd"
)

// cli is cliMain with the daemon's environment cleared per test, so a variable
// left in the runner's environment cannot decide which rung of the precedence
// chain a test is exercising.
//
// It also points the token file inside a temp directory: the default
// (/var/lib/aiboxd/token) is root's state directory, and a test that reached
// it would either fail on permission or — run as root — write a credential onto
// the host. A test that is ABOUT the path states its own with withTokenPath,
// and this respects it.
func cli(t *testing.T, env map[string]string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	clearDaemonEnv(t)
	t.Setenv(options.TokenFileEnvName(), filepath.Join(t.TempDir(), "token"))
	for name, value := range env {
		t.Setenv(name, value)
	}
	var out, errb bytes.Buffer
	code = rootcli.Run(args, &out, &errb)
	return code, out.String(), errb.String()
}

// clearDaemonEnv unsets every variable the precedence chain consults, for the
// same reason: a test of `-dns` against a runner that happens to export
// AIBOXD_DNS would be green for the wrong rung.
func clearDaemonEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{options.HTTPEnvName(), options.AuthTokenEnvName(), options.TokenFileEnvName(), options.DNSEnvName(), options.GIDPolicyEnvName(), options.ConfigEnvName()} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
}

// TestClearDaemonEnvCoversHTTPAndTokenFile pins that the local helper unsets
// the address and token-file variables as well as the rest of the chain.
func TestClearDaemonEnvCoversHTTPAndTokenFile(t *testing.T) {
	for _, name := range []string{options.HTTPEnvName(), options.TokenFileEnvName()} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "sentinel")
			clearDaemonEnv(t)
			if got, ok := os.LookupEnv(name); ok && got != "" {
				t.Errorf("clearDaemonEnv left %s=%q set", name, got)
			}
		})
	}
}

// configFile writes cfg into a temp file and returns its path. The file is 0600
// because it may hold the token.
func configFile(t *testing.T, cfg string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// --- 2. an unknown subcommand is usage, exit 2 -------------------------------

// TestUnknownSubcommandIsUsage pins the exit CODE, not the message.
//
// MUTATION: return 1 instead of 2 for an unknown command. A caller (a unit, a
// script, a Makefile) tells "the command ran and failed" from "you typed it
// wrong" by the exit code alone; collapsing the two makes a typo look like a
// daemon that could not start, and a retry policy cannot distinguish them.
func TestUnknownSubcommandIsUsage(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "star")
	if code != 2 {
		t.Fatalf("unknown subcommand exited %d, want 2 (usage). stdout=%q stderr=%q",
			code, stdout, stderr)
	}
	if !strings.Contains(stderr, "star") {
		t.Errorf("the refusal does not name the unknown command: %q", stderr)
	}
	if !strings.Contains(stderr, "SYNOPSIS") {
		t.Errorf("the refusal does not print the usage text: %q", stderr)
	}
}

// TestNoSubcommandIsUsage: the root alone is a help request, not a usage error.
// It used to run the demo; that behaviour now has a name (`run`), so the bare
// binary prints the top-level page on STDOUT and exits 0, while a mistyped
// command remains a usage error on stderr.
func TestNoSubcommandIsUsage(t *testing.T) {
	code, stdout, stderr := cli(t, nil)
	if code != 0 {
		t.Fatalf("no subcommand exited %d, want 0 (stderr %q)", code, stderr)
	}
	if !strings.Contains(stdout, "SYNOPSIS") {
		t.Errorf("no usage on stdout: %q", stdout)
	}
	if stderr != "" {
		t.Errorf("bare root wrote to stderr: %q", stderr)
	}
}

// TestHelpIsSuccess: `help`, `-h` and `--help` print usage on STDOUT and exit 0.
// Help that was ASKED for goes to stdout; a usage ERROR goes to stderr.
func TestHelpIsSuccess(t *testing.T) {
	for _, arg := range []string{"help", "-h", "--help", "-help"} {
		t.Run(arg, func(t *testing.T) {
			code, stdout, stderr := cli(t, nil, arg)
			if code != 0 {
				t.Fatalf("%s exited %d, want 0", arg, code)
			}
			if !strings.Contains(stdout, "SYNOPSIS") {
				t.Errorf("%s printed no usage on stdout: %q", arg, stdout)
			}
			if stderr != "" {
				t.Errorf("%s wrote to stderr: %q", arg, stderr)
			}
		})
	}
}

// TestEveryDocumentedCommandExistsAndHasHelp: every command the usage text lists
// is dispatched, and answers `<cmd> -h` with its own usage line on exit 0. A
// command that is documented but missing is a lie in the one place an operator
// looks first.
func TestEveryDocumentedCommandExistsAndHasHelp(t *testing.T) {
	_, usage, _ := cli(t, nil, "help")
	for _, cmd := range []string{"run", "status", "version", "help"} {
		if !strings.Contains(usage, "\n  "+cmd+" ") {
			t.Errorf("the usage text does not list the %q command:\n%s", cmd, usage)
		}
		if cmd != "help" {
			if _, ok := rootcli.Commands[cmd]; !ok {
				t.Errorf("the usage text documents %q but nothing dispatches it", cmd)
			}
		}
		code, stdout, _ := cli(t, nil, cmd, "-h")
		if code != 0 {
			t.Fatalf("%s -h exited %d, want 0", cmd, code)
		}
		// The command ANSWERED FOR ITSELF. The exact frame differs by command
		// (`run`/`status` take a man-page frame, `version` and `help` print a
		// short usage block), so the assertion is the part that must hold for
		// every one of them: the output names this command.
		if !strings.Contains(stdout, "aiboxd "+cmd) {
			t.Errorf("%s -h does not name itself in its usage: %q", cmd, stdout)
		}
	}
}

// TestUnknownFlagOnASubcommandIsUsage: exit 2, and the error names the flag.
//
// MUTATION: ignore an unknown flag (or exit 1). A mistyped -auth-token would
// then start the daemon against the environment's token, and the operator's
// deliberate value would be silently absent.
func TestUnknownFlagOnASubcommandIsUsage(t *testing.T) {
	for _, cmd := range []string{"run", "status", "version"} {
		t.Run(cmd, func(t *testing.T) {
			code, _, stderr := cli(t, nil, cmd, "-no-such-flag")
			if code != 2 {
				t.Fatalf("%s -no-such-flag exited %d, want 2", cmd, code)
			}
			if !strings.Contains(stderr, "no-such-flag") {
				t.Errorf("%s refused an unknown flag without naming it: %q", cmd, stderr)
			}
		})
	}
}

// TestStrayPositionalArgumentIsUsage: `aiboxd run extra` is a typo, not a
// command.
func TestStrayPositionalArgumentIsUsage(t *testing.T) {
	code, _, stderr := cli(t, nil, "run", "extra")
	if code != 2 {
		t.Fatalf("run with a stray argument exited %d, want 2", code)
	}
	if !strings.Contains(stderr, "extra") {
		t.Errorf("the refusal does not name the stray argument: %q", stderr)
	}
}

// TestConfigValueIsValidatedLikeAFlag: a syntactically valid file carrying a
// semantically wrong value fails startup through the SAME validation the flag
// goes through, so the file cannot smuggle in a value argv would have refused.
func TestConfigValueIsValidatedLikeAFlag(t *testing.T) {
	path := configFile(t, "backend = \"reall\"\n")
	code, _, stderr := cli(t, nil, "run", "-config", path)
	if code != 1 {
		t.Fatalf("run -config with backend=reall exited %d, want 1", code)
	}
	if !strings.Contains(stderr, "reall") {
		t.Errorf("the startup error does not name the rejected backend: %q", stderr)
	}
}

// --- 7. version --------------------------------------------------------------

// TestVersionExitsZeroAndPrintsAVersion: a semantic version, the Go toolchain
// that built it, the build information's VCS revision when there is one, and the
// pinned asset versions. The pins are the point: a bug report that says "kata
// 4.4.0" without saying which upstream release is 1 GiB of unverifiable guessing.
func TestVersionExitsZeroAndPrintsAVersion(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "version")
	if code != 0 {
		t.Fatalf("version exited %d (stderr %q)", code, stderr)
	}
	for _, want := range []string{
		"aiboxd " + versioncmd.Version,
		"go " + versioncmd.GoVersion(),
		"firecracker: " + versioncmd.FirecrackerVersion,
		"kata: " + versioncmd.KataVersion,
		"assets: firecracker=" + versioncmd.FirecrackerVersion + " kata=" + versioncmd.KataVersion,
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("version output does not contain %q:\n%s", want, stdout)
		}
	}
	if !semverPattern.MatchString(stdout) {
		t.Errorf("version output does not start with a semantic version:\n%s", stdout)
	}
}

// TestVersionPrintsEachPinOnce: the pins come from this binary's own package, and
// a copy of the asset tool's constants would drift silently. Exactly one
// occurrence of each means there is one source.
func TestVersionPrintsEachPinOnce(t *testing.T) {
	_, stdout, _ := cli(t, nil, "version")
	for _, pin := range []string{
		"firecracker=" + versioncmd.FirecrackerVersion,
		"kata=" + versioncmd.KataVersion,
	} {
		if n := strings.Count(stdout, pin); n != 1 {
			t.Errorf("version output contains %q %d time(s), want 1:\n%s", pin, n, stdout)
		}
	}
}

// TestVersionIsReadOnlyAndTakesNoConfig: `version` answers a question about the
// binary, so it must not read -config (a broken config must not stop a bug report
// being filed) and must not need root.
func TestVersionIgnoresAConfigFile(t *testing.T) {
	path := configFile(t, "backend = \"definitely-not-a-backend\"\n")
	code, stdout, stderr := cli(t, nil, "version", "-config", path)
	if code != 0 {
		t.Fatalf("version -config <broken> exited %d; it must not read the config (%q)", code, stderr)
	}
	if !strings.Contains(stdout, "aiboxd "+versioncmd.Version) {
		t.Errorf("version printed no version line: %q", stdout)
	}
}

// TestRemovedServeIsUsage: `serve` was removed rather than shipped as an alias.
//
// It existed to "exit 0 once the listener is bound", but nothing implemented that:
// `runDaemon` ignored the flag, so `serve` behaved exactly like `run` while its help
// page claimed otherwise. A command whose help lies is worse than no command, so it
// is gone and the name is now USAGE (exit 2) rather than a silent synonym.
//
// MUTATION: leave `serve` in the table (an alias with no behaviour), or answer the
// name with exit 0. Either way an operator who read the old help believes they have
// a readiness signal they do not have.
func TestRemovedServeIsUsage(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "serve")
	if code != 2 {
		t.Fatalf("serve exited %d, want 2 (usage): it was removed, not aliased", code)
	}
	if stdout != "" {
		t.Errorf("serve printed to stdout: %q", stdout)
	}
	if !strings.Contains(stderr, "serve") {
		t.Errorf("the refusal does not name the command: %q", stderr)
	}
	if !strings.Contains(stderr, "SYNOPSIS") {
		t.Errorf("the refusal does not print the usage text: %q", stderr)
	}
}

// TestRunIsTheOnlyDaemonCommand: the dispatch table must hold exactly the commands
// the usage text lists, so a removed command cannot linger as a hidden entry.
//
// MUTATION: re-add a command to the map without documenting it (or the reverse).
// TestEveryDocumentedCommandExistsAndHasHelp catches the documented-but-missing
// direction; this catches the dispatched-but-undocumented one.
func TestRunIsTheOnlyDaemonCommand(t *testing.T) {
	// The daemon has one command that SERVES (`run`); everything else in the
	// table is a client-side tool that shares the binary. The set is pinned so a
	// command cannot arrive undocumented, and the name records the rule: there is
	// still exactly one daemon command.
	want := map[string]bool{
		"run": true, "sandbox": true, "sandbox-dev": true, "status": true, "version": true,
		"assets": true, "sdk": true, "install": true, "uninstall": true,
		// The five clients of a RUNNING daemon. They are client-side tools like
		// `sandbox` (the daemon-backed group), so the name of this test still
		// records the rule it protects: `run` remains the one command that serves.
		"create": true, "list": true, "get": true, "exec": true, "stop": true,
		// delete removes the inert record a stop leaves behind; it is a client of
		// the running daemon like stop and start.
		"delete": true,
		// start is the sixth client: it resumes a stopped sandbox, which is the
		// answer to the 410 the session routes emit, and it is a client of the
		// running daemon for the same reason stop is.
		"start": true,
		// The detached-command pair and the filesystem group, also clients of a
		// runnning daemon, plus `config`, which reads a file and no daemon at all.
		"stdin": true, "logs": true, "fs": true, "config": true,
		// completion prints a static shell completion script and reads nothing.
		"completion": true,
		// dev runs the repository's local gates: `make check` and `make
		// conformance` without make. It is a tool, not a daemon client.
		"dev": true,
	}
	for name := range rootcli.Commands {
		if !want[name] {
			t.Errorf("the dispatch table holds %q, which is not one of the documented commands", name)
		}
	}
	for name := range want {
		if _, ok := rootcli.Commands[name]; !ok {
			t.Errorf("the dispatch table does not hold %q", name)
		}
	}
}

// semverPattern is "MAJOR.MINOR.PATCH" at the start of the output. The version
// command's first line is exactly `aiboxd <that>`, so a caller — a script, a
// packaging recipe — can parse it without reading the other four lines.
var semverPattern = regexp.MustCompile(`^aiboxd \d+\.\d+\.\d+`)

// firstLine is the usage line a `-h` printed, for the assertion that a command
// answered for ITSELF rather than printing the top-level help.
func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
