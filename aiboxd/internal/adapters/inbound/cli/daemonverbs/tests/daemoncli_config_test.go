package tests

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// TestEnvNamesCoverTheWholePrecedenceChain pins that the shared test env list
// includes every variable the chain consults, so a test clearing it cannot be
// moved by the runner's AIBOXD_HTTP or AIBOXD_TOKEN_FILE.
func TestEnvNamesCoverTheWholePrecedenceChain(t *testing.T) {
	names := testhelp.EnvNames()
	for _, want := range []string{options.HTTPEnvName(), options.TokenFileEnvName()} {
		found := false
		for _, name := range names {
			if name == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("testhelp.EnvNames() is missing %s: %v", want, names)
		}
	}
}

// TestDaemonVerbDiscoversInstalledConfig pins config discovery through the
// production list verb: the explicit config file names the daemon's http and
// auth-token keys, and client.NewInvocation resolves the dial target and
// credential from them with no AIBOXD_HTTP or token file in the environment.
//
// MUTATION: skip the config-file source in options.ResolveConfigWith → red,
// because the verb falls back to 127.0.0.1:8081 and fails to dial.
func TestDaemonVerbDiscoversInstalledConfig(t *testing.T) {
	f, addr := newDaemonFixture(t)
	path := testhelp.ConfigFile(t, "http = \""+addr+"\"\nauth-token = \""+f.token+"\"\n")

	testhelp.ClearDaemonEnv(t)
	t.Setenv(options.TokenFileEnvName(), filepath.Join(t.TempDir(), "token"))

	var out, errb bytes.Buffer
	code := daemonverbs.ListCmd([]string{"-config", path, "-q"}, &out, &errb)
	if code != options.ExitOK {
		t.Fatalf("list with config file exited %d (stderr %q)", code, errb.String())
	}
	if !strings.Contains(out.String(), "sb-7") {
		t.Errorf("list -q stdout = %q, want the fixture's sandbox id", out.String())
	}
	if last := f.last(t); last.auth != "Bearer "+f.token {
		t.Errorf("request Authorization = %q, want the config file's token", last.auth)
	}
	if !strings.Contains(f.listBody, "sb-7") {
		t.Errorf("fixture list body = %q", f.listBody)
	}
}
