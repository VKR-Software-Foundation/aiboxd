package tests

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/statuscmd"
)

// runStatusDiscovering runs status with an injected default-config path, so the
// caller decides what discovery consults without a mutable package global.
func runStatusDiscovering(t *testing.T, defaultConfigPath string, argv ...string) (code int, stdout, stderr string) {
	t.Helper()
	clearDaemonEnv(t)
	t.Setenv(options.TokenFileEnvName(), filepath.Join(t.TempDir(), "token"))
	var out, errb bytes.Buffer
	code = statuscmd.RunWithConfigPath(argv, defaultConfigPath, &out, &errb)
	return code, out.String(), errb.String()
}

// TestStatusUsesDefaultConfigWhenPresent: a flagless `aiboxd status` must read
// the discovered config file and report it.
func TestStatusUsesDefaultConfigWhenPresent(t *testing.T) {
	path := configFile(t, "backend = \"fake\"\n")

	code, stdout, stderr := runStatusDiscovering(t, path, "-chroot-base", t.TempDir())
	if code != options.ExitOK {
		t.Fatalf("status with discovered config exited %d: %q %q", code, stdout, stderr)
	}
	row, ok := findRow(stdout, "config")
	if !ok {
		t.Fatalf("report has no config row:\n%s", stdout)
	}
	if !strings.Contains(row, path) {
		t.Errorf("config row = %q, want it to name the discovered path %s", row, path)
	}
	backendRow, ok := findRow(stdout, "backend")
	if !ok || !strings.Contains(backendRow, "fake") {
		t.Errorf("backend row = %q (ok=%v), want fake from the discovered config", backendRow, ok)
	}
}

// TestStatusExplicitConfigOverridesDefault: an explicit -config wins over
// discovery, even when it is not the first token in argv.
func TestStatusExplicitConfigOverridesDefault(t *testing.T) {
	defaultPath := configFile(t, "backend = \"not-a-backend\"\n")
	explicitPath := configFile(t, "backend = \"fake\"\n")

	code, stdout, stderr := runStatusDiscovering(t, defaultPath,
		"-chroot-base", t.TempDir(), "-config", explicitPath)
	if code != options.ExitOK {
		t.Fatalf("status with explicit -config exited %d: %q %q", code, stdout, stderr)
	}
	row, ok := findRow(stdout, "config")
	if !ok {
		t.Fatalf("report has no config row:\n%s", stdout)
	}
	if !strings.Contains(row, explicitPath) {
		t.Errorf("config row = %q, want explicit %s", row, explicitPath)
	}
	if strings.Contains(row, defaultPath) {
		t.Errorf("config row = %q, default %s must not override explicit -config", row, defaultPath)
	}
	if !strings.Contains(stdout, "fake") {
		t.Errorf("status did not use the explicit config's backend: %q", stdout)
	}
}

// TestStatusQuietWithConfigIsNotUsageError: -quiet must compose with -config
// when -quiet precedes it.
func TestStatusQuietWithConfigIsNotUsageError(t *testing.T) {
	path := configFile(t, "backend = \"fake\"\n")

	code, stdout, stderr := runStatusDiscovering(t, "", "-quiet", "-config", path)
	if code == options.ExitUsage {
		t.Fatalf("status -quiet -config was a usage error: %q", stderr)
	}
	if code != options.ExitOK {
		t.Fatalf("status -quiet -config exited %d: %q %q", code, stdout, stderr)
	}
	if stdout != "" {
		t.Errorf("status -quiet printed to stdout: %q", stdout)
	}
	if stderr != "" {
		t.Errorf("status -quiet wrote to stderr: %q", stderr)
	}
}

// TestStatusEmptyDefaultConfigPathDisablesDiscovery: an empty default path
// turns discovery off, so a host file cannot leak into a test.
func TestStatusEmptyDefaultConfigPathDisablesDiscovery(t *testing.T) {
	path := configFile(t, "backend = \"not-a-backend\"\n")

	code, stdout, stderr := runStatusDiscovering(t, "", "-chroot-base", t.TempDir())
	if code != options.ExitOK {
		t.Fatalf("status with discovery disabled exited %d: %q %q", code, stdout, stderr)
	}
	if strings.Contains(stdout, path) {
		t.Errorf("status named the disabled config %s:\n%s", path, stdout)
	}
	row, ok := findRow(stdout, "config")
	if !ok || !strings.Contains(row, "(none)") {
		t.Errorf("config row = %q (ok=%v), want (none)", row, ok)
	}
}
