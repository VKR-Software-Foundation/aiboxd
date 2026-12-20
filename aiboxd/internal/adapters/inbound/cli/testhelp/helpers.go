package testhelp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
)

// EnvNames is every environment variable the configuration precedence chain
// consults. A test that wants the chain's FLAG rung has to clear all of them, and
// the list is derived from the chain's own constants so a new variable cannot be
// forgotten by the tests that clear them.
func EnvNames() []string {
	return []string{
		options.AuthTokenEnvName(),
		options.DNSEnvName(),
		options.GIDPolicyEnvName(),
		options.ConfigEnvName(),
	}
}

// ClearDaemonEnv unsets every variable the precedence chain consults, so a test
// of `-dns` against a runner that happens to export AIBOXD_DNS is not green for
// the wrong rung.
func ClearDaemonEnv(t *testing.T) {
	t.Helper()
	for _, name := range EnvNames() {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
}

// ConfigFile writes cfg into a temp file and returns its path. The file is 0600
// because it may hold the token.
func ConfigFile(t *testing.T, cfg string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// SeedFile writes a file called name under dir, so a configuration whose asset
// paths must EXIST can name one.
func SeedFile(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatalf("seed %s: %v", p, err)
	}
	return p
}

// FirstLine is the first line of s, which is what a usage error's message is
// asserted against.
func FirstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// SectionHeaders is every help-page section header, in page order. Bounding a
// section's body needs the whole ordered list, so it lives here rather than in
// one test file.
var SectionHeaders = []string{
	"NAME", "SYNOPSIS", "DESCRIPTION", "COMMANDS", "GLOBAL OPTIONS",
	"RUN OPTIONS", "CHECKS", "REAL BACKEND", "EXIT STATUS", "EXAMPLES", "SEE ALSO",
}

// SectionStart is the offset of a section header at the start of a line, or -1.
func SectionStart(help, header string) int {
	if strings.HasPrefix(help, header+"\n") {
		return 0
	}
	if i := strings.Index(help, "\n"+header+"\n"); i >= 0 {
		return i + 1
	}
	return -1
}

// SectionBody is the text between a section's header and the next section.
func SectionBody(t *testing.T, help, header string) string {
	t.Helper()
	at := SectionStart(help, header)
	if at < 0 {
		t.Fatalf("no %s section in:\n%s", header, help)
	}
	body := help[at+len(header)+1:]
	next := len(body)
	for _, other := range SectionHeaders {
		if other == header {
			continue
		}
		if i := SectionStart(body, other); i >= 0 && i < next {
			next = i
		}
	}
	return strings.TrimRight(body[:next], "\n")
}

// RenderedHelp is the root page with the dispatch table's own command
// summaries, which is what `aiboxd help` prints.
func RenderedHelp(t *testing.T, table func() (names, descs []string)) string {
	t.Helper()
	return options.RootHelpWithTable(table)
}

// RootHelp is the root page as the binary renders it: the dispatch table's own
// commands plus the flag sets. Every "the page says X" assertion reads this
// rather than a copy, so a page that stops rendering reds.
func RootHelp(t *testing.T) string {
	t.Helper()
	return options.RootHelp()
}

// EnvLookup is env as the configuration chain sees it: a LOOKUP rather than the
// process environment, so a test states which rung it is on and cannot be moved
// by the runner's environment.
func EnvLookup(env map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	}
}
