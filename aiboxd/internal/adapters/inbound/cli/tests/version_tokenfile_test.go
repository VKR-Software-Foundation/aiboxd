package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/versioncmd"
)

// --- version --------------------------------------------------------------

// TestVersionCreatesNoTokenFile: `version` reports the build and must work on a
// host where nothing else does, so it reads no configuration and writes nothing.
//
// MUTATION: route version through the daemon's configuration path → the file
// appears, red.
func TestVersionWritesNoTokenFile(t *testing.T) {
	path := versionTokenPath(t)
	t.Setenv(options.TokenFileEnvName(), path)

	code, stdout, stderr := runVersion(t)
	if code != options.ExitOK {
		t.Fatalf("version exited %d: %q", code, stderr)
	}
	if strings.Contains(stdout, path) {
		t.Errorf("version mentions the token file %q; it reads no configuration", path)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("version created %s (stat err %v)", path, err)
	}
}

// TestVersionIsOverridableAtLinkTime: the version is a var so a build can still
// -X it (that is how this test substitutes one), even though nothing in the
// repository does any more: the release version comes from the embedded VERSION
// file. A const could not be substituted and the assertion could not be made.
func TestVersionIsOverridableAtLinkTime(t *testing.T) {
	orig := versioncmd.Version
	t.Cleanup(func() { versioncmd.Version = orig })
	versioncmd.Version = "9.9.9-link-time"

	code, stdout, stderr := runVersion(t)
	if code != options.ExitOK {
		t.Fatalf("version exited %d: %q", code, stderr)
	}
	if !strings.Contains(stdout, "aiboxd 9.9.9-link-time") {
		t.Errorf("version did not print the overridden version:\n%s", stdout)
	}
}

// runVersion runs `aiboxd version` in-process.
func runVersion(t *testing.T) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb strings.Builder
	code = versioncmd.VersionCmd(nil, &out, &errb)
	return code, out.String(), errb.String()
}

// versionTokenPath is a token path inside a fresh temp directory, not yet created.
func versionTokenPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "token")
}
