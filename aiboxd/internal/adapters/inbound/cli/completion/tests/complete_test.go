package tests

import (
	"strings"
	"testing"

	rootcli "aiboxd/internal/adapters/inbound/cli"
)

func TestCompleteStaticRootCommandsAndAliases(t *testing.T) {
	code, stdout, stderr := runComplete(t, "")
	if code != 0 || stderr != "" {
		t.Fatalf("__complete exited %d with stderr %q, want 0 and empty", code, stderr)
	}
	for name := range rootcli.Commands {
		if !hasCandidate(stdout, name) {
			t.Errorf("__complete does not offer root command %q:\n%s", name, stdout)
		}
	}
	for _, want := range []string{"help", "ps", "inspect"} {
		if !hasCandidate(stdout, want) {
			t.Errorf("__complete does not offer %q:\n%s", want, stdout)
		}
	}
	if hasCandidate(stdout, "__complete") {
		t.Errorf("__complete must stay hidden from its own candidate list:\n%s", stdout)
	}
}

func TestCompleteStaticPrefixFilteringAndEmptyCurrent(t *testing.T) {
	code, noArgs, stderr := runComplete(t)
	if code != 0 || stderr != "" {
		t.Fatalf("__complete with no args exited %d with stderr %q", code, stderr)
	}
	code, empty, stderr := runComplete(t, "")
	if code != 0 || stderr != "" {
		t.Fatalf("__complete '' exited %d with stderr %q", code, stderr)
	}
	if noArgs != empty {
		t.Errorf("__complete with no args and __complete '' differ:\n%s\n---\n%s", noArgs, empty)
	}
	code, filtered, stderr := runComplete(t, "comp")
	if code != 0 || stderr != "" {
		t.Fatalf("__complete comp exited %d with stderr %q", code, stderr)
	}
	if !hasCandidate(filtered, "completion") {
		t.Errorf("prefix 'comp' does not offer completion:\n%s", filtered)
	}
	for _, unwanted := range []string{"run", "status", "sandbox"} {
		if hasCandidate(filtered, unwanted) {
			t.Errorf("prefix 'comp' offered %q:\n%s", unwanted, filtered)
		}
	}
}

func TestCompleteStaticGroupSubverbsIncludingAliases(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "sandbox",
			args: []string{"sandbox", ""},
			want: []string{"create", "ls", "inspect", "exec", "logs", "start", "stop", "delete", "stdin", "help", "list", "ps", "get"},
		},
		{
			name: "fs",
			args: []string{"fs", ""},
			want: []string{"write", "read", "mkdir", "help"},
		},
		{
			name: "sandbox-dev",
			args: []string{"sandbox-dev", ""},
			want: []string{"create", "list", "get", "exec", "stop", "help"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runComplete(t, tc.args...)
			if code != 0 || stderr != "" {
				t.Fatalf("__complete %v exited %d with stderr %q", tc.args, code, stderr)
			}
			for _, want := range tc.want {
				if !hasCandidate(stdout, want) {
					t.Errorf("__complete %v does not offer %q:\n%s", tc.args, want, stdout)
				}
			}
		})
	}
}

func TestCompleteStaticCompletionShells(t *testing.T) {
	code, stdout, stderr := runComplete(t, "completion", "")
	if code != 0 || stderr != "" {
		t.Fatalf("__complete completion '' exited %d with stderr %q", code, stderr)
	}
	for _, shell := range []string{"bash", "zsh", "fish"} {
		if !hasCandidate(stdout, shell) {
			t.Errorf("completion shells lack %q:\n%s", shell, stdout)
		}
	}
	code, filtered, stderr := runComplete(t, "completion", "b")
	if code != 0 || stderr != "" {
		t.Fatalf("__complete completion b exited %d with stderr %q", code, stderr)
	}
	if !hasCandidate(filtered, "bash") {
		t.Errorf("completion prefix 'b' lacks bash:\n%s", filtered)
	}
	for _, unwanted := range []string{"zsh", "fish"} {
		if hasCandidate(filtered, unwanted) {
			t.Errorf("completion prefix 'b' offered %q:\n%s", unwanted, filtered)
		}
	}
}

func TestCompleteStaticFlagsAndBackendValues(t *testing.T) {
	code, rootFlags, stderr := runComplete(t, "-")
	if code != 0 || stderr != "" {
		t.Fatalf("__complete - exited %d with stderr %q", code, stderr)
	}
	if !hasCandidate(rootFlags, "-config") {
		t.Errorf("root flags lack -config:\n%s", rootFlags)
	}
	code, runFlags, stderr := runComplete(t, "run", "-")
	if code != 0 || stderr != "" {
		t.Fatalf("__complete run - exited %d with stderr %q", code, stderr)
	}
	for _, want := range []string{"-backend", "-http", "-auth-token", "-token-file", "-config", "-image"} {
		if !hasCandidate(runFlags, want) {
			t.Errorf("run flags lack %q:\n%s", want, runFlags)
		}
	}
	code, getFlags, stderr := runComplete(t, "get", "-")
	if code != 0 || stderr != "" {
		t.Fatalf("__complete get - exited %d with stderr %q", code, stderr)
	}
	for _, want := range []string{"-json", "-http", "-auth-token", "-token-file", "-config", "-h", "-help"} {
		if !hasCandidate(getFlags, want) {
			t.Errorf("get flags lack %q:\n%s", want, getFlags)
		}
	}
	code, backend, stderr := runComplete(t, "-backend", "")
	if code != 0 || stderr != "" {
		t.Fatalf("__complete -backend '' exited %d with stderr %q", code, stderr)
	}
	for _, want := range []string{"fake", "real"} {
		if !hasCandidate(backend, want) {
			t.Errorf("-backend values lack %q:\n%s", want, backend)
		}
	}
	code, filtered, stderr := runComplete(t, "run", "-backend", "f")
	if code != 0 || stderr != "" {
		t.Fatalf("__complete run -backend f exited %d with stderr %q", code, stderr)
	}
	if !hasCandidate(filtered, "fake") {
		t.Errorf("-backend prefix 'f' lacks fake:\n%s", filtered)
	}
	if hasCandidate(filtered, "real") {
		t.Errorf("-backend prefix 'f' offered real:\n%s", filtered)
	}
	code, installBackend, stderr := runComplete(t, "install", "-backend", "")
	if code != 0 || stderr != "" {
		t.Fatalf("__complete install -backend '' exited %d with stderr %q", code, stderr)
	}
	for _, want := range []string{"fake", "real"} {
		if !hasCandidate(installBackend, want) {
			t.Errorf("install -backend values lack %q:\n%s", want, installBackend)
		}
	}
}

func TestCompleteStaticFlagValueDirectives(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "config file", args: []string{"install", "-config", ""}, want: ":file"},
		{name: "assets dir", args: []string{"install", "-assets-dir", ""}, want: ":dir"},
		{name: "token file", args: []string{"run", "-token-file", ""}, want: ":file"},
		{name: "chroot dir", args: []string{"run", "-chroot-base", ""}, want: ":dir"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runComplete(t, tc.args...)
			if code != 0 || stderr != "" {
				t.Fatalf("__complete %v exited %d with stderr %q", tc.args, code, stderr)
			}
			if !hasCandidate(stdout, tc.want) {
				t.Errorf("__complete %v lacks directive %q:\n%s", tc.args, tc.want, stdout)
			}
		})
	}
	code, closed, stderr := runComplete(t, "get", "-")
	if code != 0 || stderr != "" {
		t.Fatalf("__complete get - exited %d with stderr %q", code, stderr)
	}
	if strings.Contains(closed, ":file") || strings.Contains(closed, ":dir") {
		t.Errorf("closed flag list emitted a path directive:\n%s", closed)
	}
}

func TestCompleteDoubleDashHandling(t *testing.T) {
	cases := [][]string{
		{"run", "--", "-"},
		{"exec", "--", ""},
		{"exec", "sb-1", "--", ""},
		{"exec", "sb-1", "--", "-"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stdout, stderr := runComplete(t, args...)
			if code != 0 || stderr != "" {
				t.Fatalf("__complete %v exited %d with stderr %q", args, code, stderr)
			}
			if stdout != "" {
				t.Errorf("__complete %v printed candidates after --: %q", args, stdout)
			}
		})
	}
}

func TestCompleteHiddenFromRootHelpAndNeverRendersHelp(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"help"}} {
		code, stdout, stderr := runCLI(args...)
		if code != 0 || stderr != "" {
			t.Fatalf("aiboxd %v exited %d with stderr %q", args, code, stderr)
		}
		if strings.Contains(stdout, "__complete") {
			t.Errorf("aiboxd %v lists hidden __complete:\n%s", args, stdout)
		}
	}
	for _, args := range [][]string{{"-h"}, {"--help"}, {"help", "-h"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stdout, stderr := runComplete(t, args...)
			if code != 0 {
				t.Fatalf("__complete %v exited %d, want 0", args, code)
			}
			if stderr != "" {
				t.Errorf("__complete %v wrote to stderr: %q", args, stderr)
			}
			for _, pageMarker := range []string{"SYNOPSIS", "EXIT STATUS", "NAME\n"} {
				if strings.Contains(stdout, pageMarker) {
					t.Errorf("__complete %v rendered a help page:\n%s", args, stdout)
				}
			}
		})
	}
}

func TestCompleteAlwaysExitsZeroAndSilentOnErrors(t *testing.T) {
	cases := [][]string{
		{"bogus", ""},
		{"bogus", "-", ""},
		{"get", "-config", "/definitely/not/a/config.toml", ""},
		{"run", "-no-such-flag", ""},
		{"exec", "--", "--no-such-thing", ""},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, _, stderr := runComplete(t, args...)
			if code != 0 {
				t.Fatalf("__complete %v exited %d, want 0", args, code)
			}
			if stderr != "" {
				t.Errorf("__complete %v wrote to stderr: %q", args, stderr)
			}
		})
	}
}
