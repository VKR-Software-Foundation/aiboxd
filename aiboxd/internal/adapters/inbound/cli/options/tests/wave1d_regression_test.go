package tests

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
)

// UsageErr wraps a cause for ExitFor; the cause must remain reachable through
// errors.Is/As as well as the usage sentinel.
func TestUsageErrPreservesTheUnderlyingCause(t *testing.T) {
	cause := errors.New("bad flag value")
	err := options.UsageErr(cause)
	if !errors.Is(err, options.ErrUsage) {
		t.Errorf("UsageErr(%v) does not wrap ErrUsage: %v", cause, err)
	}
	if !errors.Is(err, cause) {
		t.Errorf("UsageErr(%v) dropped its cause; errors.Is cannot see it: %v", cause, err)
	}
}

// ConfigTables is the schema's public view; mutating it must not rewrite the
// package's own closed table set.
func TestConfigTablesReturnsACopy(t *testing.T) {
	first := options.ConfigTables()
	if first["log"] == nil {
		t.Fatalf("ConfigTables() has no log table: %v", first)
	}
	first["log"]["file"] = false
	first["injected"] = map[string]bool{"x": true}

	second := options.ConfigTables()
	if !second["log"]["file"] {
		t.Errorf("mutating the map returned by ConfigTables changed the package schema")
	}
	if _, ok := second["injected"]; ok {
		t.Errorf("mutating the map returned by ConfigTables added an injected table")
	}
}

// PersistSuppliedToken must report a token path it cannot inspect or write
// rather than returning nil and leaving the operator thinking it persisted.
func TestPersistSuppliedTokenReportsWriteFailure(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("seed blocker: %v", err)
	}
	t.Cleanup(options.SetTestTokenPath(filepath.Join(blocker, "token")))

	o := &options.Options{}
	if err := o.PersistSuppliedToken("supplied"); err == nil {
		t.Fatal("PersistSuppliedToken returned nil when the token path cannot be inspected or created")
	}
}

// ResolveStartupToken must surface a persistence failure instead of reporting the
// supplied token as persisted.
func TestResolveStartupTokenPropagatesPersistFailure(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("seed blocker: %v", err)
	}
	t.Cleanup(options.SetTestTokenPath(filepath.Join(blocker, "token")))

	o := options.RealFlagSet("-auth-token=supplied")
	if _, _, err := o.ResolveStartupToken(); err == nil {
		t.Fatal("ResolveStartupToken returned nil when persisting the supplied token failed")
	}
}

// A pre-existing token directory is never chmodded: it may be a shared or
// system-managed directory (the unit creates /var/lib/aiboxd 0755), and the
// token file itself is 0600. Only a directory this call creates is 0700.
func TestPersistSuppliedTokenPreservesExistingTokenDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tokendir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir token dir: %v", err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("chmod token dir: %v", err)
	}
	tokenPath := filepath.Join(dir, "token")
	t.Cleanup(options.SetTestTokenPath(tokenPath))

	o := &options.Options{}
	if err := o.PersistSuppliedToken("supplied"); err != nil {
		t.Fatalf("PersistSuppliedToken: %v", err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat token dir: %v", err)
	}
	if fi.Mode().Perm() != 0o755 {
		t.Errorf("pre-existing token dir mode = %04o, want unchanged 0755", fi.Mode().Perm())
	}
	tfi, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("stat token file: %v", err)
	}
	if tfi.Mode().Perm() != 0o600 {
		t.Errorf("token file mode = %04o, want 0600", tfi.Mode().Perm())
	}
	body, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read token file: %v", err)
	}
	if got := strings.TrimSpace(string(body)); got != "supplied" {
		t.Errorf("token file = %q, want %q", got, "supplied")
	}
}
