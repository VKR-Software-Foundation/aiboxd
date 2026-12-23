package tests

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host/install/options"
	"aiboxd/internal/adapters/outbound/host/install/preflight"
)

func TestValidatePath(t *testing.T) {
	for _, p := range []string{"/usr/local", "/usr/share/aiboxd/assets", "/etc/aiboxd/config.toml"} {
		if err := preflight.ValidatePath("path", p); err != nil {
			t.Errorf("ValidatePath(%q) = %v, want nil", p, err)
		}
	}
	for _, tc := range []struct{ p, want string }{
		{"", "is empty"},
		{"relative/path", "must be an absolute path"},
		{`/usr/"quote`, "contains a quote or backslash"},
		{"/usr/ctl\x01", "contains a control character"},
		{"/", "must not be the filesystem root"},
		{"/usr/../etc", `must not contain a ".." segment`},
		{"/usr/./local", "must be a clean path"},
	} {
		err := preflight.ValidatePath("path", tc.p)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("ValidatePath(%q) = %v, want error containing %q", tc.p, err, tc.want)
		}
	}
}

func TestRecordedPrefixInReadsUnitAndConfig(t *testing.T) {
	unit := "[Service]\nExecStart=/usr/local/bin/aiboxd -config /etc/aiboxd/config.toml run -assets-dir=/custom/assets\n"
	if got := preflight.RecordedPrefixIn("aiboxd.service", unit); got != "/custom/assets" {
		t.Errorf("RecordedPrefixIn(unit) = %q, want /custom/assets", got)
	}
	cfg := "# comment assets-dir = \"/wrong\"\nassets-dir = \"/from/config\"\n"
	if got := preflight.RecordedPrefixIn("config.toml", cfg); got != "/from/config" {
		t.Errorf("RecordedPrefixIn(config) = %q, want /from/config", got)
	}
}

// TestRecordedPrefixInIgnoresSectionedAndQuotedKeys pins L6: the install
// record is a bare top-level `assets-dir` key, not a key inside a table and
// not a quoted key (which the daemon's strict parser rejects as non-bare).
func TestRecordedPrefixInIgnoresSectionedAndQuotedKeys(t *testing.T) {
	sectioned := "[log]\nassets-dir = \"/wrong\"\n"
	if got := preflight.RecordedPrefixIn("config.toml", sectioned); got != "" {
		t.Errorf("RecordedPrefixIn(sectioned) = %q, want no record", got)
	}
	quoted := "\"assets-dir\" = \"/wrong\"\n"
	if got := preflight.RecordedPrefixIn("config.toml", quoted); got != "" {
		t.Errorf("RecordedPrefixIn(quoted key) = %q, want no record", got)
	}
	top := "\"other\" = \"x\"\nassets-dir = \"/right\"\n"
	if got := preflight.RecordedPrefixIn("config.toml", top); got != "/right" {
		t.Errorf("RecordedPrefixIn(top-level) = %q, want /right", got)
	}
}

func TestResolvedAssetsPrefixUsesDefaultWhenWritable(t *testing.T) {
	opts := options.DefaultOpts()
	opts.FS = &options.FSOps{Writable: func(string) error { return nil }}
	if got := preflight.ResolvedAssetsPrefix(opts); got != options.InstalledAssetsDir {
		t.Errorf("ResolvedAssetsPrefix = %q, want %q", got, options.InstalledAssetsDir)
	}
}

func TestResolvedAssetsPrefixFallsBackWhenDefaultUnwritable(t *testing.T) {
	opts := options.DefaultOpts()
	opts.StateDir = "/state"
	opts.FS = &options.FSOps{Writable: func(string) error { return errors.New("read-only") }}
	if got := preflight.ResolvedAssetsPrefix(opts); got != "/state/assets" {
		t.Errorf("ResolvedAssetsPrefix = %q, want /state/assets", got)
	}
}

func TestResolvedAssetsPrefixKeepsCustomPrefix(t *testing.T) {
	opts := options.DefaultOpts()
	opts.AssetsPrefix = "/custom/assets"
	opts.FS = &options.FSOps{Writable: func(string) error {
		t.Fatal("Writable called for a custom asset prefix")
		return nil
	}}
	if got := preflight.ResolvedAssetsPrefix(opts); got != "/custom/assets" {
		t.Errorf("ResolvedAssetsPrefix = %q, want /custom/assets", got)
	}
}

func TestValidateRuntimeDirsRefusesNonDirectory(t *testing.T) {
	dest := t.TempDir()
	opts := &options.Opts{DestDir: dest, StateDir: "/state"}
	if err := os.WriteFile(filepath.Join(dest, "state"), []byte("x"), 0o644); err != nil {
		t.Fatalf("seed state file: %v", err)
	}
	err := preflight.ValidateRuntimeDirs(opts)
	if err == nil || !strings.Contains(err.Error(), "exists but is not a directory") {
		t.Errorf("ValidateRuntimeDirs = %v, want a not-a-directory error", err)
	}
}
