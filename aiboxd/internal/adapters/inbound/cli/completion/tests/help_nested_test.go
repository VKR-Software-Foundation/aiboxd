package tests

import (
	"strings"
	"testing"
)

func TestCompleteHelpNestedGroupSubverbs(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		want     []string
		unwanted []string
	}{
		{
			name:     "root",
			args:     []string{"help", ""},
			want:     []string{"sandbox", "fs", "sandbox-dev", "assets", "sdk", "help", "ps", "inspect"},
			unwanted: []string{"write", "mkdir", "latest"},
		},
		{
			name:     "sandbox",
			args:     []string{"help", "sandbox", ""},
			want:     []string{"create", "ls", "inspect", "exec", "logs", "start", "stop", "delete", "stdin", "help", "list", "ps", "get"},
			unwanted: []string{"completion", "run", "sandbox", "fs"},
		},
		{
			name:     "sandbox prefix",
			args:     []string{"help", "sandbox", "l"},
			want:     []string{"ls", "list", "logs"},
			unwanted: []string{"create", "sandbox", "completion"},
		},
		{
			name:     "fs",
			args:     []string{"help", "fs", ""},
			want:     []string{"write", "read", "mkdir", "help"},
			unwanted: []string{"completion", "run", "sandbox"},
		},
		{
			name:     "sandbox-dev",
			args:     []string{"help", "sandbox-dev", ""},
			want:     []string{"create", "list", "get", "exec", "stop", "help"},
			unwanted: []string{"completion", "sandbox", "fs"},
		},
		{
			name:     "assets",
			args:     []string{"help", "assets", ""},
			want:     []string{"fetch", "verify", "status", "clean", "help"},
			unwanted: []string{"completion", "sandbox", "run"},
		},
		{
			name:     "sdk",
			args:     []string{"help", "sdk", ""},
			want:     []string{"latest"},
			unwanted: []string{"completion", "sandbox", "run"},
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
			for _, unwanted := range tc.unwanted {
				if hasCandidate(stdout, unwanted) {
					t.Errorf("__complete %v offered %q:\n%s", tc.args, unwanted, stdout)
				}
			}
		})
	}
}

func TestCompleteHelpNestedDoesNotOfferRootCommandsAfterCommand(t *testing.T) {
	cases := [][]string{
		{"help", "completion", ""},
		{"help", "ps", ""},
		{"help", "bogus", ""},
		{"help", "sandbox", "ls", ""},
		{"help", "sandbox", "get", ""},
		{"help", "sandbox", "-"},
		{"help", "-"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stdout, stderr := runComplete(t, args...)
			if code != 0 || stderr != "" {
				t.Fatalf("__complete %v exited %d with stderr %q", args, code, stderr)
			}
			if stdout != "" {
				t.Errorf("__complete %v printed candidates: %q", args, stdout)
			}
		})
	}
}
