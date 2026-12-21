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

// TestDefaultConfigPathIsConsultedWhenPresent: discovery appends -config <path>
// when the installed file exists and the root args name no config.
func TestDefaultConfigPathIsConsultedWhenPresent(t *testing.T) {
	path := configFile(t, "backend = \"fake\"\n")
	t.Cleanup(options.SetTestDefaultConfigPath(path))
	if got := options.DefaultConfigPath(); got != path {
		t.Errorf("DefaultConfigPath() = %q, want %q", got, path)
	}

	rootArgs := []string{"-some-root-arg"}
	got := options.ApplyDefaultConfig(rootArgs)
	want := []string{"-some-root-arg", "-config", path}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ApplyDefaultConfig(%v) = %v, want %v", rootArgs, got, want)
	}
	if !reflect.DeepEqual(rootArgs, []string{"-some-root-arg"}) {
		t.Errorf("ApplyDefaultConfig mutated the caller's slice: %v", rootArgs)
	}

	// A slice with spare capacity must not have its backing array written.
	spare := make([]string, 1, 4)
	spare[0] = "-x"
	_ = options.ApplyDefaultConfig(spare)
	if spare[:cap(spare)][1] != "" {
		t.Errorf("ApplyDefaultConfig wrote into the caller's backing array: %q", spare[:cap(spare)])
	}
}

// TestApplyDefaultConfigLeavesExplicitConfigAlone: an explicit -config or
// --config, separate or = form, is the operator's choice.
func TestApplyDefaultConfigLeavesExplicitConfigAlone(t *testing.T) {
	path := configFile(t, "backend = \"fake\"\n")
	t.Cleanup(options.SetTestDefaultConfigPath(path))
	cases := map[string][]string{
		"-config separate":  {"-config", "/tmp/explicit.toml"},
		"--config separate": {"--config", "/tmp/explicit.toml"},
		"-config=value":     {"-config=/tmp/explicit.toml"},
		"--config=value":    {"--config=/tmp/explicit.toml"},
		"after another arg": {"-x", "--config=/tmp/explicit.toml"},
	}
	for name, in := range cases {
		got := options.ApplyDefaultConfig(in)
		if !reflect.DeepEqual(got, in) {
			t.Errorf("%s: ApplyDefaultConfig(%v) = %v, want unchanged", name, in, got)
		}
	}
}

// TestApplyDefaultConfigIgnoresAMissingFile: discovery is silent when the
// installed file does not exist.
func TestApplyDefaultConfigIgnoresAMissingFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.toml")
	t.Cleanup(options.SetTestDefaultConfigPath(missing))
	in := []string{"-x"}
	if got := options.ApplyDefaultConfig(in); !reflect.DeepEqual(got, in) {
		t.Errorf("ApplyDefaultConfig(%v) = %v, want unchanged for missing %s", in, got, missing)
	}
}

// TestApplyDefaultConfigWithEmptySeamIsDisabled: an empty seam turns discovery
// off entirely.
func TestApplyDefaultConfigWithEmptySeamIsDisabled(t *testing.T) {
	t.Cleanup(options.SetTestDefaultConfigPath(""))
	in := []string{"-x"}
	if got := options.ApplyDefaultConfig(in); !reflect.DeepEqual(got, in) {
		t.Errorf("ApplyDefaultConfig(%v) = %v, want unchanged when discovery is disabled", in, got)
	}
}

// TestSetTestDefaultConfigPathRestoresThePreviousValue: the returned restore
// function puts the package var back.
func TestSetTestDefaultConfigPathRestoresThePreviousValue(t *testing.T) {
	before := options.DefaultConfigPath()
	restore := options.SetTestDefaultConfigPath("/tmp/opencode/override.toml")
	if got := options.DefaultConfigPath(); got != "/tmp/opencode/override.toml" {
		t.Errorf("DefaultConfigPath() = %q, want the override", got)
	}
	restore()
	if got := options.DefaultConfigPath(); got != before {
		t.Errorf("after restore DefaultConfigPath() = %q, want %q", got, before)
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
	t.Cleanup(options.SetTestDefaultConfigPath(path))
	got := options.ApplyDefaultConfig(nil)
	want := []string{"-config", path}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ApplyDefaultConfig(nil) = %v, want %v so the config resolver reports the unreadable file", got, want)
	}
}
