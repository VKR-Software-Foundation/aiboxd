package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/daemonverbs/client"
	"aiboxd/internal/adapters/inbound/cli/options"
)

// TestTokenFilePrecedence pins the configurable token path's chain: flag >
// environment > config file > default, and the default stays the state
// directory's token.
func TestTokenFilePrecedence(t *testing.T) {
	if got := options.TokenFileFlagName(); got != "token-file" {
		t.Errorf("token file flag = %q, want token-file", got)
	}
	if got := options.TokenFileEnvName(); got != "AIBOXD_TOKEN_FILE" {
		t.Errorf("token file env = %q, want AIBOXD_TOKEN_FILE", got)
	}

	o, _, err := resolved(t, nil, nil, nil)
	if err != nil {
		t.Fatalf("options.ResolveConfig: %v", err)
	}
	if got, want := o.TokenPath(), options.DefaultTokenPath(); got != want {
		t.Errorf("default token path = %q, want %q", got, want)
	}

	cfg := configFile(t, `token-file = "/from/config"`+"\n")
	if !options.ConfigKeys()["token-file"] {
		t.Error("token-file is not an accepted config key")
	}
	o, _, err = resolved(t, []string{"-config", cfg}, nil, nil)
	if err != nil {
		t.Fatalf("options.ResolveConfig(config): %v", err)
	}
	if got := o.TokenPath(); got != "/from/config" {
		t.Errorf("config token path = %q, want /from/config", got)
	}

	o, _, err = resolved(t, []string{"-config", cfg}, nil,
		map[string]string{options.TokenFileEnvName(): "/from/env"})
	if err != nil {
		t.Fatalf("options.ResolveConfig(env): %v", err)
	}
	if got := o.TokenPath(); got != "/from/env" {
		t.Errorf("env token path = %q, want /from/env", got)
	}

	o, _, err = resolved(t, []string{"-config", cfg},
		[]string{"-token-file=/from/flag"},
		map[string]string{options.TokenFileEnvName(): "/from/env"})
	if err != nil {
		t.Fatalf("options.ResolveConfig(flag): %v", err)
	}
	if got := o.TokenPath(); got != "/from/flag" {
		t.Errorf("flag token path = %q, want /from/flag", got)
	}
}

// TestConfiguredTokenFileIsUsedByRun pins that the generated token is written to
// the configured path and that the startup line and status report name that path.
func TestConfiguredTokenFileIsUsedByRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "token")
	o, _, err := resolved(t, nil, []string{"-token-file=" + path}, nil)
	if err != nil {
		t.Fatalf("options.ResolveConfig: %v", err)
	}

	token, src, err := o.ResolveStartupToken()
	if err != nil {
		t.Fatalf("ResolveStartupToken: %v", err)
	}
	if src != options.TokenGenerated {
		t.Errorf("token source = %v, want TokenGenerated", src)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read generated token %s: %v", path, err)
	}
	if got := strings.TrimSpace(string(body)); got != token {
		t.Errorf("token file = %q, want the generated token %q", got, token)
	}
	if line := o.AuthSummary(token, src); !strings.Contains(line, path) {
		t.Errorf("startup line %q does not name the configured token path %s", line, path)
	}

	observedSrc, state := o.ResolveObservedToken()
	if observedSrc != options.TokenFile {
		t.Errorf("observed token source = %v, want TokenFile", observedSrc)
	}
	if row := state.Row(observedSrc); !strings.Contains(row, path) || !strings.Contains(row, "readable") {
		t.Errorf("status token row %q does not name readable path %s", row, path)
	}
}

// TestSuppliedTokenPersistsToConfiguredTokenFile pins that a supplied token is
// persisted beside the generated one at the configured path.
func TestSuppliedTokenPersistsToConfiguredTokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "custom-token")
	o, _, err := resolved(t, nil, []string{"-token-file=" + path, "-auth-token=supplied"}, nil)
	if err != nil {
		t.Fatalf("options.ResolveConfig: %v", err)
	}

	token, src, err := o.ResolveStartupToken()
	if err != nil {
		t.Fatalf("ResolveStartupToken: %v", err)
	}
	if token != "supplied" || src != options.TokenFlag {
		t.Errorf("resolved (%q, %v), want (supplied, TokenFlag)", token, src)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read persisted token %s: %v", path, err)
	}
	if got := strings.TrimSpace(string(body)); got != "supplied" {
		t.Errorf("persisted token = %q, want supplied", got)
	}
	if line := o.AuthSummary(token, src); !strings.Contains(line, path) {
		t.Errorf("startup line %q does not name the configured token path %s", line, path)
	}
}

// TestTokenFileConfigKeyReachesObservedToken pins that the config file's
// token-file key reaches status's read-only view.
func TestTokenFileConfigKeyReachesObservedToken(t *testing.T) {
	cfg := configFile(t, `token-file = "/from/config/token"`+"\n")
	o, _, err := resolved(t, []string{"-config", cfg}, nil, nil)
	if err != nil {
		t.Fatalf("options.ResolveConfig: %v", err)
	}
	src, state := o.ResolveObservedToken()
	if row := state.Row(src); !strings.Contains(row, "/from/config/token") {
		t.Errorf("status token row %q does not name the config file's token-file", row)
	}
}

// TestDialTargetUsesConfiguredTokenFile pins that the client verbs read the
// configured token file rather than the built-in default.
func TestDialTargetUsesConfiguredTokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("custom-token\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	o, _, err := resolved(t, nil, []string{"-token-file=" + path}, nil)
	if err != nil {
		t.Fatalf("options.ResolveConfig: %v", err)
	}
	addr, token, tokenPath, err := client.DialTarget(o)
	if err != nil {
		t.Fatalf("client.DialTarget: %v", err)
	}
	if addr != client.DefaultAddr || token != "custom-token" || tokenPath != path {
		t.Errorf("DialTarget = (%q, %q, %q), want (%q, custom-token, %q)",
			addr, token, tokenPath, client.DefaultAddr, path)
	}
}

// TestHelpMentionsTheTokenFileFlag pins that the run page names the flag that
// moves the token file.
func TestHelpMentionsTheTokenFileFlag(t *testing.T) {
	sec := options.RealBackendSection()
	if body := strings.Join(sec.Lines, "\n"); !strings.Contains(body, "-token-file") {
		t.Errorf("REAL BACKEND section does not mention -token-file:\n%s", body)
	}
}
