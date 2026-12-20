package tests

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"strings"
	"testing"
)

// TestMaxSandboxesFlagPrecedence pins the flag > config > default chain for
// -max-sandboxes.
//
// It is a table over the three rungs because the value decides whether a daemon
// refuses creates at all: a config file that silently lost to the flag's default,
// or a flag that lost to the file, would both report as "capacity configured" while
// admitting a different number.
//
// MUTATION: register the flag with a non-zero default -> red on "default", which
// expects 0 (uncapped).
// MUTATION: skip the "max-sandboxes" entry in configKeys -> the file rung errors
// with "unknown key", red.
func TestMaxSandboxesFlagPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  string
		argv []string
		want int
	}{
		{name: "default", cfg: "", argv: nil, want: 0},
		{name: "config only", cfg: "max-sandboxes = 8\n", argv: nil, want: 8},
		{name: "flag only", cfg: "", argv: []string{"-max-sandboxes=5"}, want: 5},
		{name: "flag beats config", cfg: "max-sandboxes = 8\n", argv: []string{"-max-sandboxes=5"}, want: 5},
		// An explicit 0 on the flag must beat a configured limit: "uncapped" is a
		// value an operator can ask for, not an absence.
		{name: "flag 0 beats config", cfg: "max-sandboxes = 8\n", argv: []string{"-max-sandboxes=0"}, want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rootArgs, flags []string
			if tc.cfg != "" {
				rootArgs = []string{"-config", testhelp.ConfigFile(t, tc.cfg)}
			}
			flags = append(flags, tc.argv...)
			opts, _, err := options.ResolveConfig(rootArgs, flags, nil)
			if err != nil {
				t.Fatalf("options.ResolveConfig: %v", err)
			}
			if opts.MaxSandboxes() != tc.want {
				t.Errorf("maxSandboxes = %d, want %d", opts.MaxSandboxes(), tc.want)
			}
		})
	}
}

// TestMaxSandboxesTypoIsRefusedNamingFileAndLine: a misspelled key must not be
// ignored, because ignoring it silently removes the limit the operator wrote.
//
// The assertion is on file:line, not merely on the error: the whole value of the
// strict parser is pointing at the line that is wrong.
//
// MUTATION: drop "max-sandboxes" from configKeys -> the CORRECT spelling reds above
// (this test still passes, which is why the precedence table exists as well).
func TestMaxSandboxesTypoIsRefusedNamingFileAndLine(t *testing.T) {
	path := testhelp.ConfigFile(t, "backend = \"fake\"\nmax-sandboxess = 8\n")
	_, _, err := options.ResolveConfig([]string{"-config", path}, nil, nil)
	if err == nil {
		t.Fatal("a misspelled max-sandboxess was accepted, so the limit it meant is silently absent")
	}
	if !strings.Contains(err.Error(), "max-sandboxess") {
		t.Errorf("the error does not name the key: %v", err)
	}
	if !strings.Contains(err.Error(), path+":2") {
		t.Errorf("the error does not name %s:2, so the operator cannot find the line: %v", path, err)
	}
}

// TestMaxSandboxesNegativeIsRefusedAtStartup: the flag reaches sandbox.NewMaxSandboxes,
// which refuses a negative value. It must be refused on the COMMAND LINE's line, not
// turned into an unconfigured limit.
//
// MUTATION: clamp a negative value to 0 instead of refusing -> red, the daemon starts
// uncapped after the operator asked for a limit.
func TestMaxSandboxesNegativeIsRefusedAtStartup(t *testing.T) {
	_, _, err := options.ResolveConfig(nil, []string{"-max-sandboxes=-1"}, nil)
	if err == nil {
		t.Fatal("run accepted -max-sandboxes=-1; a negative limit is a typo, not 'uncapped'")
	}
	if !strings.Contains(err.Error(), "max-sandboxes") {
		t.Errorf("the error does not name the flag: %v", err)
	}
}

// TestMaxSandboxesIsNotAnEnvironmentVariable: applyEnvironment reads exactly three
// settings (auth token, dns, gid policy). Adding a fourth would be a decision, and
// this test is where the absence is recorded.
func TestMaxSandboxesIsNotAnEnvironmentVariable(t *testing.T) {
	env := func(name string) (string, bool) {
		if name == "AIBOXD_MAX_SANDBOXES" {
			return "8", true
		}
		return "", false
	}
	opts, _, err := options.ResolveConfig(nil, nil, env)
	if err != nil {
		t.Fatalf("options.ResolveConfig: %v", err)
	}
	if opts.MaxSandboxes() != 0 {
		t.Errorf("AIBOXD_MAX_SANDBOXES set maxSandboxes to %d; the environment carries three "+
			"settings by design and this is not one of them", opts.MaxSandboxes())
	}
}

// TestMaxSandboxesFlagIsVisibleOnTheRunPage: the flag must be on `run`'s set, where
// an operator looks for it.
func TestMaxSandboxesFlagIsVisibleOnTheRunPage(t *testing.T) {
	fs := options.NewFlagSet()
	options.RegisterFlags(fs)
	f := fs.Lookup("max-sandboxes")
	if f == nil {
		t.Fatal("-max-sandboxes is not registered on the run flag set")
	}
	if f.DefValue != "0" {
		t.Errorf("-max-sandboxes default = %q, want \"0\" (uncapped)", f.DefValue)
	}
	var typed interface{ Get() any } = f.Value.(interface{ Get() any })
	if _, ok := typed.Get().(int); !ok {
		t.Errorf("-max-sandboxes is not an int flag; the config file's integer form would be refused")
	}
	// The description must say what 0 means, or a reader cannot tell "uncapped"
	// from "refuse everything".
	if !strings.Contains(f.Usage, "0") {
		t.Errorf("-max-sandboxes usage %q does not explain 0", f.Usage)
	}
}
