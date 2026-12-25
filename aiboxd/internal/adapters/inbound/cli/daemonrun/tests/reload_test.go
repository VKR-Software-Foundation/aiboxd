package tests

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"aiboxd/internal/adapters/inbound/cli/daemonrun"
	"aiboxd/internal/adapters/inbound/cli/options"
)

// reloadDaemon is a running `aiboxd run` under test, with the means to signal
// it and observe its log. stop is idempotent and registered as cleanup so a
// failed assertion never leaves a signal handler registered for the next test.
type reloadDaemon struct {
	done chan int
	logs *lockedBuffer
	base string
	stop func() int
}

func startReloadDaemon(t *testing.T, args ...string) *reloadDaemon {
	t.Helper()
	clearDaemonEnv(t)
	t.Setenv(options.TokenFileEnvName(), filepath.Join(t.TempDir(), "token"))

	done := make(chan int, 1)
	logs := newLockedBuffer()
	var out bytes.Buffer
	go func() {
		done <- daemonrun.Run(args, &out, logs)
	}()
	waitForRunOutput(t, done, logs.String, logs.changed(), "serving the Vercel-compatible API")

	base := servingBase(t, logs.String())
	var once sync.Once
	var code int
	stop := func() int {
		once.Do(func() {
			if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
				t.Errorf("send SIGTERM: %v", err)
				code = -1
				return
			}
			select {
			case code = <-done:
			case <-time.After(5 * time.Second):
				t.Errorf("run did not stop after SIGTERM")
				code = -1
			}
		})
		return code
	}
	t.Cleanup(func() { _ = stop() })
	return &reloadDaemon{done: done, logs: logs, base: base, stop: stop}
}

func servingBase(t *testing.T, logged string) string {
	t.Helper()
	i := strings.Index(logged, "http://")
	if i < 0 {
		t.Fatalf("log has no serving address: %q", logged)
	}
	fields := strings.Fields(logged[i:])
	if len(fields) == 0 {
		t.Fatalf("log has no address after http://: %q", logged)
	}
	return fields[0]
}

func writeReloadConfig(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config %s: %v", path, err)
	}
}

func sendSIGHUP(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatalf("send SIGHUP: %v", err)
	}
}

var reloadHTTP = &http.Client{Timeout: 5 * time.Second}

func reloadRequest(t *testing.T, method, url, token, body string) (int, string) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, url, r)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := reloadHTTP.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp.StatusCode, string(got)
}

func createReloadSandbox(t *testing.T, base, token, name string) (int, string) {
	t.Helper()
	body := `{"projectId":"prj_x","image":"vercel/sandbox/universal:latest","name":"` + name + `","ports":[3000]}`
	return reloadRequest(t, http.MethodPost, base+"/v3/sandboxes", token, body)
}

// TestReloadSIGHUPAppliesReloadableKeysAndKeepsServing: SIGHUP is a RELOAD, not
// a shutdown. The daemon re-reads its config file, applies the reloadable keys
// (capacity, token, dns, vmm no-file pair), logs each applied value with the
// token redacted, refuses the restart-required keys that changed, and keeps
// serving with the new token and capacity.
func TestReloadSIGHUPAppliesReloadableKeysAndKeepsServing(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	writeReloadConfig(t, cfgPath, strings.Join([]string{
		`backend = "fake"`,
		`auth-token = "old-token"`,
		`dns = ["203.0.113.9"]`,
		`max-sandboxes = 5`,
	}, "\n")+"\n")

	d := startReloadDaemon(t, "-config", cfgPath, "-http=127.0.0.1:0")
	if status, body := reloadRequest(t, http.MethodGet, d.base+"/v2/sandboxes", "old-token", ""); status != http.StatusOK {
		t.Fatalf("GET with the startup token answered %d: %s", status, body)
	}

	writeReloadConfig(t, cfgPath, strings.Join([]string{
		`backend = "fake"`,
		`auth-token = "new-token"`,
		`dns = ["198.51.100.9"]`,
		`max-sandboxes = 1`,
		`vmm-no-file = 2048`,
		`vmm-no-file-ceiling = 4096`,
		`chroot-base = "/var/tmp/aiboxd-reload-elsewhere"`,
		`http = "127.0.0.1:1"`,
		`vmm-uid = 1234`,
		`vmm-gid = 1234`,
		// Startup state like netns-dir: the egress runner took its firewall
		// frontend at startup, so a reload must SAY it needs a restart instead
		// of silently applying nothing.
		`firewall-backend = "nft"`,
	}, "\n")+"\n")
	sendSIGHUP(t)

	waitForRunOutput(t, d.done, d.logs.String, d.logs.changed(),
		"reloaded: max-sandboxes=1",
		"reloaded: auth-token=(redacted)",
		"reloaded: dns=198.51.100.9",
		"reloaded: vmm-no-file=2048",
		"reloaded: vmm-no-file-ceiling=4096",
		"reload refused: chroot-base (restart required)",
		"reload refused: http (restart required)",
		"reload refused: vmm-uid (restart required)",
		"reload refused: vmm-gid (restart required)",
		"reload refused: firewall-backend (restart required)",
	)
	logged := d.logs.String()
	for _, forbidden := range []string{"new-token", "old-token", "reload refused: backend"} {
		if strings.Contains(logged, forbidden) {
			t.Errorf("reload log contains %q: %q", forbidden, logged)
		}
	}

	if status, _ := reloadRequest(t, http.MethodGet, d.base+"/v2/sandboxes", "old-token", ""); status != http.StatusUnauthorized {
		t.Errorf("GET with the pre-reload token answered %d, want 401", status)
	}
	if status, body := reloadRequest(t, http.MethodGet, d.base+"/v2/sandboxes", "new-token", ""); status != http.StatusOK {
		t.Fatalf("GET with the reloaded token answered %d: %s", status, body)
	}
	if status, body := createReloadSandbox(t, d.base, "new-token", "reload-one"); status != http.StatusOK {
		t.Fatalf("first create after reload answered %d: %s", status, body)
	}
	if status, body := createReloadSandbox(t, d.base, "new-token", "reload-two"); status != http.StatusServiceUnavailable || !strings.Contains(body, "sandbox_capacity_exhausted") {
		t.Fatalf("second create past the reloaded capacity answered %d: %s, want 503 sandbox_capacity_exhausted", status, body)
	}
	if code := d.stop(); code != options.ExitOK {
		t.Fatalf("run exited %d after SIGTERM, want %d", code, options.ExitOK)
	}
}

// TestReloadMalformedConfigKeepsPreviousValuesAndServes: a config file that
// stops parsing on reload is logged and the daemon keeps running on the values
// it already had.
func TestReloadMalformedConfigKeepsPreviousValuesAndServes(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	writeReloadConfig(t, cfgPath, "backend = \"fake\"\nauth-token = \"tok\"\ndns = [\"203.0.113.9\"]\nmax-sandboxes = 1\n")
	d := startReloadDaemon(t, "-config", cfgPath, "-http=127.0.0.1:0")

	writeReloadConfig(t, cfgPath, "backend = \"fake\"\nthis line has no equals sign\n")
	sendSIGHUP(t)

	waitForRunOutput(t, d.done, d.logs.String, d.logs.changed(),
		"reload failed:", "keeping current values")
	logged := d.logs.String()
	if strings.Contains(logged, "reloaded:") {
		t.Errorf("a malformed reload logged an applied key: %q", logged)
	}
	if status, body := reloadRequest(t, http.MethodGet, d.base+"/v2/sandboxes", "tok", ""); status != http.StatusOK {
		t.Fatalf("GET after malformed reload answered %d: %s", status, body)
	}
	if status, body := createReloadSandbox(t, d.base, "tok", "malformed-one"); status != http.StatusOK {
		t.Fatalf("first create after malformed reload answered %d: %s", status, body)
	}
	if status, body := createReloadSandbox(t, d.base, "tok", "malformed-two"); status != http.StatusServiceUnavailable || !strings.Contains(body, "sandbox_capacity_exhausted") {
		t.Fatalf("capacity after malformed reload answered %d: %s, want the previous limit kept", status, body)
	}
	if code := d.stop(); code != options.ExitOK {
		t.Fatalf("run exited %d after SIGTERM, want %d", code, options.ExitOK)
	}
}

// TestReloadDeletedConfigKeepsRunning: a config file removed under a running
// daemon is logged as a reload failure and the daemon keeps serving.
func TestReloadDeletedConfigKeepsRunning(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	writeReloadConfig(t, cfgPath, "backend = \"fake\"\nauth-token = \"tok\"\ndns = [\"203.0.113.9\"]\n")
	d := startReloadDaemon(t, "-config", cfgPath, "-http=127.0.0.1:0")

	if err := os.Remove(cfgPath); err != nil {
		t.Fatalf("remove config: %v", err)
	}
	sendSIGHUP(t)

	waitForRunOutput(t, d.done, d.logs.String, d.logs.changed(),
		"reload failed:", "keeping current values")
	if status, body := reloadRequest(t, http.MethodGet, d.base+"/v2/sandboxes", "tok", ""); status != http.StatusOK {
		t.Fatalf("GET after deleted-config reload answered %d: %s", status, body)
	}
	if code := d.stop(); code != options.ExitOK {
		t.Fatalf("run exited %d after SIGTERM, want %d", code, options.ExitOK)
	}
}

// TestReloadWithoutConfigFileKeepsRunning: with no -config there is nothing to
// re-read, but SIGHUP is still not a shutdown.
func TestReloadWithoutConfigFileKeepsRunning(t *testing.T) {
	d := startReloadDaemon(t, "-config", "", "-backend=fake", "-http=127.0.0.1:0",
		"-dns=203.0.113.9", "-auth-token=tok")
	sendSIGHUP(t)

	waitForRunOutput(t, d.done, d.logs.String, d.logs.changed(),
		"reload: no config file", "keeping current values")
	if status, body := reloadRequest(t, http.MethodGet, d.base+"/v2/sandboxes", "tok", ""); status != http.StatusOK {
		t.Fatalf("GET after reload without a config answered %d: %s", status, body)
	}
	if code := d.stop(); code != options.ExitOK {
		t.Fatalf("run exited %d after SIGTERM, want %d", code, options.ExitOK)
	}
}

// TestReloadAbsentKeysKeepStartupValues: keys absent from the config file are
// not applied on reload, so flag-derived startup values (token, dns) survive a
// reload that only changes max-sandboxes.
func TestReloadAbsentKeysKeepStartupValues(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	writeReloadConfig(t, cfgPath, "backend = \"fake\"\n")
	d := startReloadDaemon(t, "-config", cfgPath, "-http=127.0.0.1:0",
		"-dns=203.0.113.9", "-auth-token=flag-token", "-max-sandboxes=1")

	if status, body := createReloadSandbox(t, d.base, "flag-token", "absent-one"); status != http.StatusOK {
		t.Fatalf("first create answered %d: %s", status, body)
	}
	writeReloadConfig(t, cfgPath, "backend = \"fake\"\nmax-sandboxes = 2\n")
	sendSIGHUP(t)

	waitForRunOutput(t, d.done, d.logs.String, d.logs.changed(), "reloaded: max-sandboxes=2")
	logged := d.logs.String()
	for _, forbidden := range []string{"reloaded: auth-token", "reloaded: dns"} {
		if strings.Contains(logged, forbidden) {
			t.Errorf("absent key was applied on reload (%q): %q", forbidden, logged)
		}
	}
	if status, body := reloadRequest(t, http.MethodGet, d.base+"/v2/sandboxes", "flag-token", ""); status != http.StatusOK {
		t.Fatalf("GET with the startup flag token after reload answered %d: %s", status, body)
	}
	if status, body := createReloadSandbox(t, d.base, "flag-token", "absent-two"); status != http.StatusOK {
		t.Fatalf("second create after raising capacity to 2 answered %d: %s", status, body)
	}
	if code := d.stop(); code != options.ExitOK {
		t.Fatalf("run exited %d after SIGTERM, want %d", code, options.ExitOK)
	}
}
