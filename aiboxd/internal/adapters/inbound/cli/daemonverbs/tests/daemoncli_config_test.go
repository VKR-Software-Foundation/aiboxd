package tests

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/client"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"context"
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

// TestDaemonVerbDiscoversInstalledConfig pins default-config discovery on the
// client verbs: with no -config and no AIBOXD_HTTP, a verb reaches the daemon
// named by the installed config file's http and auth-token keys.
//
// MUTATION: drop options.ApplyDefaultConfig from client.NewInvocation → red,
// because the verb falls back to 127.0.0.1:8081 and fails to dial.
func TestDaemonVerbDiscoversInstalledConfig(t *testing.T) {
	f, addr := newDaemonFixture(t)
	path := testhelp.ConfigFile(t, "http = \""+addr+"\"\nauth-token = \""+f.token+"\"\n")

	testhelp.ClearDaemonEnv(t)

	inv, err := client.NewInvocationWithConfigPath("list", []string{"-q"}, path)
	if err != nil {
		t.Fatalf("list with default config: %v", err)
	}
	sandboxes, err := inv.Client.List(context.Background())
	if err != nil {
		t.Fatalf("list with default config: %v", err)
	}
	if len(sandboxes) == 0 || sandboxes[0].Name != "sb-7" {
		t.Errorf("list = %+v, want the fixture's sandbox id", sandboxes)
	}
	if last := f.last(t); last.auth != "Bearer "+f.token {
		t.Errorf("request Authorization = %q, want the config file's token", last.auth)
	}
	if !strings.Contains(f.listBody, "sb-7") {
		t.Errorf("fixture list body = %q", f.listBody)
	}
}
