package tests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"aiboxd/internal/adapters/inbound/cli/options"
)

type countingDaemon struct {
	url      string
	requests atomic.Int32
	auth     string
}

func newCountingDaemon(t *testing.T, names ...string) *countingDaemon {
	t.Helper()
	d := &countingDaemon{auth: "test-token"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v2/sandboxes" {
			http.Error(w, "unexpected route", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+d.auth {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		sandboxes := make([]map[string]string, 0, len(names))
		for _, name := range names {
			sandboxes = append(sandboxes, map[string]string{"name": name, "status": "running"})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"sandboxes": sandboxes})
	}))
	t.Cleanup(srv.Close)
	d.url = srv.URL
	return d
}

func (d *countingDaemon) args(words ...string) []string {
	out := []string{"-http", d.url, "-auth-token", d.auth}
	return append(out, words...)
}

func TestCompleteDynamicSandboxNamesForAllowedVerbs(t *testing.T) {
	topLevel := [][]string{
		{"get", ""},
		{"inspect", ""},
		{"exec", ""},
		{"stop", ""},
		{"start", ""},
		{"stdin", ""},
		{"logs", ""},
	}
	for _, words := range topLevel {
		t.Run("top/"+words[0], func(t *testing.T) {
			d := newCountingDaemon(t, "sb-alpha", "sb-beta")
			args := append(d.args(), words...)
			code, stdout, stderr := runComplete(t, args...)
			if code != 0 || stderr != "" {
				t.Fatalf("__complete %v exited %d with stderr %q", args, code, stderr)
			}
			for _, want := range []string{"sb-alpha", "sb-beta"} {
				if !hasCandidate(stdout, want) {
					t.Errorf("__complete %v lacks %q:\n%s", args, want, stdout)
				}
			}
			if got := d.requests.Load(); got != 1 {
				t.Errorf("daemon requests = %d, want 1", got)
			}
		})
	}

	group := [][]string{
		{"sandbox", "inspect", ""},
		{"sandbox", "get", ""},
		{"sandbox", "exec", ""},
		{"sandbox", "stop", ""},
		{"sandbox", "start", ""},
		{"sandbox", "stdin", ""},
		{"sandbox", "logs", ""},
		{"fs", "write", ""},
		{"fs", "read", ""},
		{"fs", "mkdir", ""},
	}
	for _, words := range group {
		t.Run("group/"+strings.Join(words[:2], " "), func(t *testing.T) {
			d := newCountingDaemon(t, "sb-alpha", "sb-beta")
			args := append(d.args(), words...)
			code, stdout, stderr := runComplete(t, args...)
			if code != 0 || stderr != "" {
				t.Fatalf("__complete %v exited %d with stderr %q", args, code, stderr)
			}
			for _, want := range []string{"sb-alpha", "sb-beta"} {
				if !hasCandidate(stdout, want) {
					t.Errorf("__complete %v lacks %q:\n%s", args, want, stdout)
				}
			}
			if got := d.requests.Load(); got != 1 {
				t.Errorf("daemon requests = %d, want 1", got)
			}
		})
	}
}

func TestCompleteDynamicSandboxNamesPrefixFiltered(t *testing.T) {
	d := newCountingDaemon(t, "sb-alpha", "sb-beta")
	args := append(d.args(), "get", "sb-a")
	code, stdout, stderr := runComplete(t, args...)
	if code != 0 || stderr != "" {
		t.Fatalf("__complete %v exited %d with stderr %q", args, code, stderr)
	}
	if !hasCandidate(stdout, "sb-alpha") {
		t.Errorf("prefix 'sb-a' lacks sb-alpha:\n%s", stdout)
	}
	if hasCandidate(stdout, "sb-beta") {
		t.Errorf("prefix 'sb-a' offered sb-beta:\n%s", stdout)
	}
	if got := d.requests.Load(); got != 1 {
		t.Errorf("daemon requests = %d, want 1", got)
	}
}

func TestCompleteDynamicNeverQueriesDaemonForExcludedContexts(t *testing.T) {
	cases := []struct {
		name  string
		words []string
	}{
		{name: "list", words: []string{"list", ""}},
		{name: "create", words: []string{"create", ""}},
		{name: "sandbox ls", words: []string{"sandbox", "ls", ""}},
		{name: "sandbox list alias", words: []string{"sandbox", "list", ""}},
		{name: "sandbox create", words: []string{"sandbox", "create", ""}},
		{name: "sandbox group", words: []string{"sandbox", ""}},
		{name: "help", words: []string{"help", ""}},
		{name: "get flags", words: []string{"get", "-"}},
		{name: "get flag value", words: []string{"get", "-http", ""}},
		{name: "exec after double dash", words: []string{"exec", "sb-1", "--", ""}},
		{name: "exec separator only", words: []string{"exec", "--", ""}},
		{name: "get second positional", words: []string{"get", "sb-1", ""}},
		{name: "fs write second positional", words: []string{"fs", "write", "sb-1", ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newCountingDaemon(t, "sb-alpha")
			args := append(d.args(), tc.words...)
			code, _, stderr := runComplete(t, args...)
			if code != 0 || stderr != "" {
				t.Fatalf("__complete %v exited %d with stderr %q", args, code, stderr)
			}
			if got := d.requests.Load(); got != 0 {
				t.Errorf("__complete %v queried the daemon %d time(s), want 0", args, got)
			}
		})
	}
}

func TestCompleteDynamicUsesExistingConfigAndEnvChain(t *testing.T) {
	t.Run("env", func(t *testing.T) {
		d := newCountingDaemon(t, "sb-env")
		code, stdout, stderr := runCompleteWithEnv(t,
			map[string]string{options.HTTPEnvName(): d.url, options.AuthTokenEnvName(): d.auth},
			"get", "")
		if code != 0 || stderr != "" {
			t.Fatalf("__complete with env exited %d with stderr %q", code, stderr)
		}
		if !hasCandidate(stdout, "sb-env") {
			t.Errorf("env chain did not return sb-env:\n%s", stdout)
		}
		if got := d.requests.Load(); got != 1 {
			t.Errorf("daemon requests = %d, want 1", got)
		}
	})

	t.Run("config", func(t *testing.T) {
		d := newCountingDaemon(t, "sb-config")
		cfg := filepath.Join(t.TempDir(), "config.toml")
		body := "http = " + strconvQuote(d.url) + "\nauth-token = " + strconvQuote(d.auth) + "\n"
		if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		code, stdout, stderr := runComplete(t, "-config", cfg, "get", "")
		if code != 0 || stderr != "" {
			t.Fatalf("__complete with config exited %d with stderr %q", code, stderr)
		}
		if !hasCandidate(stdout, "sb-config") {
			t.Errorf("config chain did not return sb-config:\n%s", stdout)
		}
		if got := d.requests.Load(); got != 1 {
			t.Errorf("daemon requests = %d, want 1", got)
		}
	})
}

func TestCompleteDynamicErrorsAreSilentAndZero(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "closed", http.StatusServiceUnavailable)
	}))
	closedURL := closed.URL
	closed.Close()

	unauth := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	t.Cleanup(unauth.Close)

	cases := []struct {
		name  string
		words []string
	}{
		{name: "unreachable", words: []string{"-http", closedURL, "-auth-token", "tok", "get", ""}},
		{name: "token missing", words: []string{"-http", closedURL, "get", ""}},
		{name: "config missing", words: []string{"-config", "/definitely/not/a/config.toml", "get", ""}},
		{name: "bad token", words: []string{"-http", unauth.URL, "-auth-token", "wrong", "get", ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			code, stdout, stderr := runComplete(t, tc.words...)
			if code != 0 {
				t.Fatalf("__complete %v exited %d, want 0", tc.words, code)
			}
			if stderr != "" {
				t.Errorf("__complete %v wrote to stderr: %q", tc.words, stderr)
			}
			if stdout != "" {
				t.Errorf("__complete %v returned candidates on failure: %q", tc.words, stdout)
			}
			if elapsed := time.Since(start); elapsed > 2*time.Second {
				t.Errorf("__complete %v took %v; daemon failure should be fast", tc.words, elapsed)
			}
		})
	}
}

func TestCompleteDynamicTimeoutIsBounded(t *testing.T) {
	var requests atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})
	start := time.Now()
	code, stdout, stderr := runComplete(t, "-http", srv.URL, "-auth-token", "test-token", "get", "")
	elapsed := time.Since(start)
	if code != 0 {
		t.Fatalf("__complete against stalled daemon exited %d, want 0", code)
	}
	if stderr != "" {
		t.Errorf("__complete against stalled daemon wrote to stderr: %q", stderr)
	}
	if stdout != "" {
		t.Errorf("__complete against stalled daemon returned candidates: %q", stdout)
	}
	if requests.Load() != 1 {
		t.Errorf("stalled daemon requests = %d, want 1", requests.Load())
	}
	if elapsed > 1500*time.Millisecond {
		t.Errorf("__complete took %v against a stalled daemon; want bounded near 300ms", elapsed)
	}
}

func strconvQuote(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}
