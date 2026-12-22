package tests

import (
	"bytes"
	"strings"
	"testing"

	rootcli "aiboxd/internal/adapters/inbound/cli"
)

func runCLI(args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = rootcli.Run(args, &out, &errb)
	return code, out.String(), errb.String()
}

// TestCompletionScriptsContainCommandsVerbsAndFlags pins the static script
// content for every supported shell: root commands from the dispatch table,
// sandbox verbs, sandbox-dev verbs, global -config and representative command
// flags. It also pins deterministic, timestamp-free output.
func TestCompletionScriptsContainCommandsVerbsAndFlags(t *testing.T) {
	shells := []string{"bash", "zsh", "fish"}
	wantTokens := []string{
		"run", "sandbox", "sandbox-dev", "install", "uninstall", "status", "completion", "config", "version", "help",
		"create", "ls", "inspect", "exec", "stop", "logs", "start", "stdin",
		"list", "get", "fetch", "verify", "clean", "write", "read", "mkdir", "latest",
		"-config", "-backend", "-image", "ps",
	}
	for _, shell := range shells {
		t.Run(shell, func(t *testing.T) {
			code, out1, err1 := runCLI("completion", shell)
			if code != 0 {
				t.Fatalf("completion %s exited %d, want 0 (stderr %q)", shell, code, err1)
			}
			if err1 != "" {
				t.Errorf("completion %s wrote to stderr: %q", shell, err1)
			}
			if strings.TrimSpace(out1) == "" {
				t.Fatalf("completion %s printed an empty script", shell)
			}
			for _, tok := range wantTokens {
				if !strings.Contains(out1, tok) {
					t.Errorf("completion %s script does not contain %q:\n%s", shell, tok, out1)
				}
			}
			code2, out2, err2 := runCLI("completion", shell)
			if code2 != 0 || err2 != "" {
				t.Fatalf("second completion %s exited %d with stderr %q", shell, code2, err2)
			}
			if out1 != out2 {
				t.Errorf("completion %s is not deterministic across runs", shell)
			}
		})
	}
}

// TestCompletionScriptShellMarkers pins each script's shell-specific entry
// point and zsh's autoload-vs-source guard.
func TestCompletionScriptShellMarkers(t *testing.T) {
	cases := []struct {
		shell string
		want  []string
	}{
		{shell: "bash", want: []string{"_aiboxd() {", "complete -F _aiboxd aiboxd"}},
		{shell: "zsh", want: []string{"#compdef aiboxd", "_aiboxd() {", "compdef _aiboxd aiboxd", `$funcstack[1]`}},
		{shell: "fish", want: []string{"complete -c aiboxd -f", "complete -c aiboxd -n"}},
	}
	for _, tc := range cases {
		t.Run(tc.shell, func(t *testing.T) {
			code, out, errText := runCLI("completion", tc.shell)
			if code != 0 || errText != "" {
				t.Fatalf("completion %s exited %d with stderr %q", tc.shell, code, errText)
			}
			for _, marker := range tc.want {
				if !strings.Contains(out, marker) {
					t.Errorf("completion %s script lacks %q", tc.shell, marker)
				}
			}
		})
	}
}

// TestCompletionRootCommandsMatchDispatchTable keeps the scripts derived from
// the root command table rather than a remembered list.
func TestCompletionRootCommandsMatchDispatchTable(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish"} {
		t.Run(shell, func(t *testing.T) {
			code, out, errText := runCLI("completion", shell)
			if code != 0 || errText != "" {
				t.Fatalf("completion %s exited %d with stderr %q", shell, code, errText)
			}
			for name := range rootcli.Commands {
				if !strings.Contains(out, name) {
					t.Errorf("completion %s script does not contain dispatch command %q", shell, name)
				}
			}
			if !strings.Contains(out, "help") {
				t.Errorf("completion %s script does not contain the help pseudo-command", shell)
			}
		})
	}
}

// TestCompletionInvalidAndMissingShellAreUsage pins the CLI convention:
// usage errors are exit 2 on stderr with empty stdout.
func TestCompletionInvalidAndMissingShellAreUsage(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "missing", args: []string{"completion"}, want: "completion"},
		{name: "invalid", args: []string{"completion", "badshell"}, want: "badshell"},
		{name: "extra", args: []string{"completion", "bash", "extra"}, want: "extra"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runCLI(tc.args...)
			if code != 2 {
				t.Fatalf("%v exited %d, want 2 (stderr %q)", tc.args, code, stderr)
			}
			if stdout != "" {
				t.Errorf("%v printed to stdout: %q", tc.args, stdout)
			}
			if stderr == "" {
				t.Errorf("%v wrote no usage error to stderr", tc.args)
			}
			if !strings.Contains(stderr, tc.want) {
				t.Errorf("%v stderr does not mention %q: %q", tc.args, tc.want, stderr)
			}
		})
	}
}

// TestCompletionHelpPage pins the manual page shape: NAME first, EXIT STATUS
// non-empty, and no "(required)" marker outside run.
func TestCompletionHelpPage(t *testing.T) {
	code, stdout, stderr := runCLI("completion", "-h")
	if code != 0 {
		t.Fatalf("completion -h exited %d, want 0 (stderr %q)", code, stderr)
	}
	if stderr != "" {
		t.Errorf("completion -h wrote to stderr: %q", stderr)
	}
	if !strings.HasPrefix(stdout, "NAME\n") {
		t.Errorf("completion -h does not start with NAME: %q", stdout)
	}
	for _, header := range []string{"SYNOPSIS", "DESCRIPTION", "OPTIONS", "EXIT STATUS", "EXAMPLES", "SEE ALSO"} {
		if !strings.Contains(stdout, "\n"+header+"\n") {
			t.Errorf("completion -h has no %s section:\n%s", header, stdout)
		}
	}
	if strings.Contains(stdout, "(required)") {
		t.Errorf("completion -h marks a flag (required):\n%s", stdout)
	}
	codeHelp, stdoutHelp, stderrHelp := runCLI("help", "completion")
	if codeHelp != 0 || stderrHelp != "" {
		t.Fatalf("help completion exited %d with stderr %q", codeHelp, stderrHelp)
	}
	if stdoutHelp != stdout {
		t.Errorf("help completion and completion -h printed different pages")
	}
}

// TestCompletionIgnoresConfigFlag pins that completion never reads a config
// file, before or after the command name.
func TestCompletionIgnoresConfigFlag(t *testing.T) {
	cases := [][]string{
		{"-config", "/definitely/not/a/config.toml", "completion", "bash"},
		{"completion", "-config", "/definitely/not/a/config.toml", "zsh"},
		{"completion", "fish", "-config=/definitely/not/a/config.toml"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stdout, stderr := runCLI(args...)
			if code != 0 {
				t.Fatalf("%v exited %d, want 0 (stderr %q)", args, code, stderr)
			}
			if stderr != "" {
				t.Errorf("%v wrote to stderr: %q", args, stderr)
			}
			if strings.TrimSpace(stdout) == "" {
				t.Errorf("%v printed no script", args)
			}
		})
	}
}
