package tests

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
)

// TestInstalledConfigPathIsThePackageInstallLocation pins the path an installed
// package writes its settings to.
func TestInstalledConfigPathIsThePackageInstallLocation(t *testing.T) {
	if got := options.InstalledConfigPath(); got != "/etc/aiboxd/config.toml" {
		t.Errorf("InstalledConfigPath() = %q, want /etc/aiboxd/config.toml", got)
	}
}

// TestDefaultConfigPathIsTheInstalledPath: discovery's default is a constant,
// not a mutable package global a test can redirect.
func TestDefaultConfigPathIsTheInstalledPath(t *testing.T) {
	if got := options.DefaultConfigPath(); got != options.InstalledConfigPath() {
		t.Errorf("DefaultConfigPath() = %q, want InstalledConfigPath() %q", got, options.InstalledConfigPath())
	}
}

// TestApplyDefaultConfigUsesTheGivenPath: discovery appends -config <path> when
// the given default file exists and the root args name no config.
func TestApplyDefaultConfigUsesTheGivenPath(t *testing.T) {
	path := configFile(t, "backend = \"fake\"\n")

	rootArgs := []string{"-some-root-arg"}
	got := options.ApplyDefaultConfig(rootArgs, path)
	want := []string{"-some-root-arg", "-config", path}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ApplyDefaultConfig(%v, %q) = %v, want %v", rootArgs, path, got, want)
	}
	if !reflect.DeepEqual(rootArgs, []string{"-some-root-arg"}) {
		t.Errorf("ApplyDefaultConfig mutated the caller's slice: %v", rootArgs)
	}

	// A slice with spare capacity must not have its backing array written.
	spare := make([]string, 1, 4)
	spare[0] = "-x"
	_ = options.ApplyDefaultConfig(spare, path)
	if spare[:cap(spare)][1] != "" {
		t.Errorf("ApplyDefaultConfig wrote into the caller's backing array: %q", spare[:cap(spare)])
	}
}

// TestApplyDefaultConfigLeavesExplicitConfigAlone: an explicit -config or
// --config, separate or = form, is the operator's choice.
func TestApplyDefaultConfigLeavesExplicitConfigAlone(t *testing.T) {
	path := configFile(t, "backend = \"fake\"\n")
	cases := map[string][]string{
		"-config separate":  {"-config", "/tmp/explicit.toml"},
		"--config separate": {"--config", "/tmp/explicit.toml"},
		"-config=value":     {"-config=/tmp/explicit.toml"},
		"--config=value":    {"--config=/tmp/explicit.toml"},
		"after another arg": {"-x", "--config=/tmp/explicit.toml"},
	}
	for name, in := range cases {
		got := options.ApplyDefaultConfig(in, path)
		if !reflect.DeepEqual(got, in) {
			t.Errorf("%s: ApplyDefaultConfig(%v, %q) = %v, want unchanged", name, in, path, got)
		}
	}
}

// TestApplyDefaultConfigIgnoresAMissingFile: discovery is silent when the
// default file does not exist.
func TestApplyDefaultConfigIgnoresAMissingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.toml")
	in := []string{"-x"}
	if got := options.ApplyDefaultConfig(in, missing); !reflect.DeepEqual(got, in) {
		t.Errorf("ApplyDefaultConfig(%v, %q) = %v, want unchanged for missing %s", in, missing, got, missing)
	}
}

// TestApplyDefaultConfigWithEmptyPathIsDisabled: an empty default path turns
// discovery off entirely.
func TestApplyDefaultConfigWithEmptyPathIsDisabled(t *testing.T) {
	in := []string{"-x"}
	if got := options.ApplyDefaultConfig(in, ""); !reflect.DeepEqual(got, in) {
		t.Errorf("ApplyDefaultConfig(%v, \"\") = %v, want unchanged when discovery is disabled", in, got)
	}
}

// TestApplyDefaultConfigAppendsOnANonENOENTStatError: a path that exists but
// cannot be stat-ed is still handed to the config resolver, which reports it.
func TestApplyDefaultConfigAppendsOnANonENOENTStatError(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("seed blocker: %v", err)
	}
	path := filepath.Join(blocker, "config.toml") // ENOTDIR, not ENOENT
	got := options.ApplyDefaultConfig(nil, path)
	want := []string{"-config", path}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ApplyDefaultConfig(nil, %q) = %v, want %v so the config resolver reports the unreadable file", path, got, want)
	}
}
