package tests

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"strings"
	"testing"
)

// TestNameVerbsRejectBlankNameLocally pins the local NAME rule for every verb
// that addresses a sandbox by name: an empty, whitespace-only or missing NAME
// is a usage error (exit 2) and NEVER reaches the daemon. Without this, an
// empty NAME is interpolated into the route as GET /v2/sandboxes/ and the
// operator sees a router-level 404 instead of a usage sentence.
//
// MUTATION: drop the NAME check from client.NewInvocation → the blank-name
// cases send a request and the zero-request assertion reds.
func TestNameVerbsRejectBlankNameLocally(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"get empty", []string{"get", ""}},
		{"get whitespace", []string{"get", "   "}},
		{"get missing", []string{"get"}},
		{"stop empty", []string{"stop", ""}},
		{"stop whitespace", []string{"stop", "\t"}},
		{"stop missing", []string{"stop"}},
		{"start empty", []string{"start", ""}},
		{"start whitespace", []string{"start", "  "}},
		{"start missing", []string{"start"}},
		{"delete empty", []string{"delete", ""}},
		{"delete whitespace", []string{"delete", "   "}},
		{"delete missing", []string{"delete"}},
		{"exec empty", []string{"exec", "", "--", "/bin/echo"}},
		{"exec whitespace", []string{"exec", "   ", "--", "/bin/echo"}},
		{"logs empty", []string{"logs", "", "cmd_1"}},
		{"logs whitespace", []string{"logs", "   ", "cmd_1"}},
		{"logs missing name", []string{"logs", "cmd_1"}},
		{"stdin empty", []string{"stdin", "", "cmd_1"}},
		{"stdin whitespace", []string{"stdin", "   ", "cmd_1"}},
		{"stdin missing name", []string{"stdin", "cmd_1"}},
		{"fs write empty", []string{"fs", "write", "", "/tmp/x"}},
		{"fs write whitespace", []string{"fs", "write", "   ", "/tmp/x"}},
		{"fs read empty", []string{"fs", "read", "", "/tmp/x"}},
		{"fs read whitespace", []string{"fs", "read", "   ", "/tmp/x"}},
		{"fs mkdir empty", []string{"fs", "mkdir", "", "/tmp/x"}},
		{"fs mkdir whitespace", []string{"fs", "mkdir", "   ", "/tmp/x"}},
		{"sandbox inspect empty", []string{"sandbox", "inspect", ""}},
		{"sandbox get whitespace", []string{"sandbox", "get", "   "}},
		{"sandbox exec empty", []string{"sandbox", "exec", "", "--", "/bin/echo"}},
		{"sandbox exec whitespace", []string{"sandbox", "exec", "   ", "--", "/bin/echo"}},
		{"sandbox stop empty", []string{"sandbox", "stop", ""}},
		{"sandbox start whitespace", []string{"sandbox", "start", "   "}},
		{"sandbox delete empty", []string{"sandbox", "delete", ""}},
		{"sandbox delete whitespace", []string{"sandbox", "delete", "   "}},
		{"sandbox delete missing", []string{"sandbox", "delete"}},
		{"sandbox logs empty", []string{"sandbox", "logs", "", "cmd_1"}},
		{"sandbox stdin whitespace", []string{"sandbox", "stdin", "   ", "cmd_1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, addr := newDaemonFixture(t)
			code, stdout, stderr := daemonCLIWithStdin(t, f, addr, strings.NewReader(""), tc.args...)
			if code != options.ExitUsage {
				t.Fatalf("%v exited %d, want %d (usage): %q", tc.args, code, options.ExitUsage, stderr)
			}
			if stdout != "" {
				t.Errorf("%v printed %q on stdout", tc.args, stdout)
			}
			if !strings.Contains(stderr, "NAME") {
				t.Errorf("%v stderr = %q, want a usage line naming NAME", tc.args, stderr)
			}
			if len(f.seen()) != 0 {
				t.Errorf("%v sent %d request(s) to the daemon; a blank NAME must be refused "+
					"before the client is called", tc.args, len(f.seen()))
			}
		})
	}
}
