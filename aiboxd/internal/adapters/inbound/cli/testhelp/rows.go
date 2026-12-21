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

// EnvLookup is env as the configuration chain sees it: a LOOKUP rather than the
// process environment, so a test states which rung it is on and cannot be moved
// by the runner's environment.
func EnvLookup(env map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		v, ok := env[name]
		return v, ok
	}
}
