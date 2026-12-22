package tests

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	rootcli "aiboxd/internal/adapters/inbound/cli"
	"aiboxd/internal/adapters/inbound/cli/options"
)

// clearCompletionEnv isolates every __complete test from the runner's daemon
// environment and from the host's /etc and /var/lib token/config paths.
func clearCompletionEnv(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		options.HTTPEnvName(),
		options.AuthTokenEnvName(),
		options.TokenFileEnvName(),
		options.DNSEnvName(),
		options.GIDPolicyEnvName(),
		options.ConfigEnvName(),
	} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
	t.Setenv(options.TokenFileEnvName(), filepath.Join(t.TempDir(), "token"))
}

func runCompleteWithEnv(t *testing.T, env map[string]string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	clearCompletionEnv(t)
	for name, value := range env {
		t.Setenv(name, value)
	}
	var out, errb bytes.Buffer
	code = rootcli.Run(append([]string{"__complete"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

func runComplete(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return runCompleteWithEnv(t, nil, args...)
}

func candidateValues(stdout string) []string {
	var out []string
	for _, line := range strings.Split(stdout, "\n") {
		if line == "" {
			continue
		}
		value, _, _ := strings.Cut(line, "\t")
		out = append(out, value)
	}
	return out
}

func hasCandidate(stdout, want string) bool {
	for _, got := range candidateValues(stdout) {
		if got == want {
			return true
		}
	}
	return false
}
