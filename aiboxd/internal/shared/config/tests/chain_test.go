package tests

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/shared/config"
)

// These tests pin the PRECEDENCE and the source tracking, which is the one thing
// the chain exists to make true: flag > environment > config file > default.

// testChain is the smallest chain that exercises all four rungs: one string flag
// with a default, one SourceValue, one Carried list.
type testChain struct {
	plain   string
	tracked config.SourceValue
	listed  *testList
	after   error
}

type testList struct {
	raw    []string
	source config.Source
}

func (l *testList) String() string          { return strings.Join(l.raw, ",") }
func (l *testList) Get() any                { return l.raw }
func (l *testList) Carried(s config.Source) { l.source = s }
func (l *testList) CarriedList(v []string, s config.Source) {
	l.raw = append([]string(nil), v...)
	l.source = s
}

// Set replaces a lower rung's list, exactly as dnsValue.Set does: the environment
// and the file each supply the WHOLE list, so a flag after either discards it
// rather than appending to it. A second flag at the same rung appends.
func (l *testList) Set(s string) error {
	if l.source < config.SourceFlag {
		l.raw = nil
	}
	l.raw = append(l.raw, s)
	l.source = config.SourceFlag
	return nil
}

func newTestChain() (*testChain, config.Sources) {
	c := &testChain{listed: &testList{}}
	s := config.Sources{
		Schema: config.Schema{
			Keys: map[string]config.Binding{
				"backend": {Key: "backend", Kind: config.SettingString},
				"auth":    {Key: "auth", Kind: config.SettingString},
				"dns":     {Key: "dns", Kind: config.SettingArray},
			},
			Tables: map[string]map[string]bool{config.LogTable: {config.LogFileKey: true}},
		},
		Flags: func(fs *flag.FlagSet) {
			fs.StringVar(&c.plain, "backend", "fake", "")
			fs.Var(&c.tracked, "auth", "")
			fs.Var(c.listed, "dns", "")
		},
		Environment: func(fs *flag.FlagSet, env config.EnvLookup) {
			if v, ok := env("AIBOXD_AUTH"); ok && strings.TrimSpace(v) != "" {
				c.tracked.SetFrom(v, config.SourceEnv)
			}
			if v, ok := env("AIBOXD_DNS"); ok && strings.TrimSpace(v) != "" {
				c.listed.CarriedList([]string{v}, config.SourceEnv)
			}
		},
		EnvFlags: map[string]string{"auth": "AIBOXD_AUTH", "dns": "AIBOXD_DNS"},
	}
	return c, s
}

func envOf(m map[string]string) config.EnvLookup {
	return func(name string) (string, bool) {
		if m == nil {
			return "", false
		}
		v, ok := m[name]
		return v, ok
	}
}

func writeFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return p
}

// The whole point, in one table: each rung beats the one below it, and the source
// is recorded so "was it set?" is answerable afterwards.
func TestFlagBeatsEnvironmentBeatsFileBeatsDefault(t *testing.T) {
	path := writeFile(t, "backend = \"config\"\nauth = \"from-file\"\ndns = [\"192.0.2.9\"]\n")

	t.Run("default when nothing supplies it", func(t *testing.T) {
		c, s := newTestChain()
		s.RootArgs = []string{"-config", path}
		s.Args = nil
		s.Env = envOf(nil)
		if _, err := s.Resolve(); err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if c.plain != "config" {
			t.Errorf("backend = %q, want the file's config", c.plain)
		}
		if c.tracked.From != config.SourceConfig {
			t.Errorf("auth source = %v, want SourceConfig", c.tracked.From)
		}
	})

	t.Run("environment beats the file", func(t *testing.T) {
		c, s := newTestChain()
		s.RootArgs = []string{"-config", path}
		s.Env = envOf(map[string]string{"AIBOXD_AUTH": "from-env", "AIBOXD_DNS": "198.51.100.7"})
		if _, err := s.Resolve(); err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if c.tracked.Value != "from-env" || c.tracked.From != config.SourceEnv {
			t.Errorf("auth = %q from %v, want from-env from SourceEnv", c.tracked.Value, c.tracked.From)
		}
		if got := c.listed.raw; len(got) != 1 || got[0] != "198.51.100.7" {
			t.Errorf("dns = %v, want the environment's single value", got)
		}
	})

	t.Run("flag beats the environment and the file", func(t *testing.T) {
		c, s := newTestChain()
		s.RootArgs = []string{"-config", path}
		s.Args = []string{"-backend=flag", "-auth=from-flag", "-dns=203.0.113.4"}
		s.Env = envOf(map[string]string{"AIBOXD_AUTH": "from-env", "AIBOXD_DNS": "198.51.100.7"})
		if _, err := s.Resolve(); err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if c.plain != "flag" {
			t.Errorf("backend = %q, want the flag's flag", c.plain)
		}
		if c.tracked.Value != "from-flag" || c.tracked.From != config.SourceFlag {
			t.Errorf("auth = %q from %v, want from-flag from SourceFlag", c.tracked.Value, c.tracked.From)
		}
		if got := c.listed.raw; len(got) != 1 || got[0] != "203.0.113.4" {
			t.Errorf("dns = %v, want ONLY the flag's value; the environment must not survive underneath", got)
		}
	})
}

// A variable that is unset or blank leaves the file's value in place: "set but
// empty" is not a value anybody meant to deploy.
func TestBlankEnvironmentDoesNotOverrideTheFile(t *testing.T) {
	path := writeFile(t, "auth = \"from-file\"\n")
	c, s := newTestChain()
	s.RootArgs = []string{"-config", path}
	s.Env = envOf(map[string]string{"AIBOXD_AUTH": "   "})
	if _, err := s.Resolve(); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if c.tracked.Value != "from-file" || c.tracked.From != config.SourceConfig {
		t.Errorf("auth = %q from %v, want the file's value", c.tracked.Value, c.tracked.From)
	}
}

// An unknown key or table is an error NAMING it, with the line: a typo in
// `auth-token` falls back to "no token", which is a daemon nobody authenticated.
func TestUnknownKeysAndTablesAreRefusedWithTheLine(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"unknown top key", "backed = \"fake\"\n", "unknown key \"backed\""},
		{"unknown table", "[nope]\nk = \"v\"\n", "unknown table [nope]"},
		{"unknown table key", "[log]\nfile = \"/x\"\nother = \"v\"\n", "unknown key \"other\" in table [log]"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := writeFile(t, c.body)
			_, s := newTestChain()
			s.RootArgs = []string{"-config", path}
			s.Env = envOf(nil)
			_, err := s.Resolve()
			if err == nil {
				t.Fatalf("Resolve accepted %q", c.body)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %q, want it to mention %q", err, c.want)
			}
		})
	}
}

// The kind is checked against the setting BEFORE the flag sees it, so
// `backend = 3` is an error with a line rather than a parse failure with none.
func TestWrongKindIsRefusedWithTheLine(t *testing.T) {
	path := writeFile(t, "backend = 3\n")
	_, s := newTestChain()
	s.RootArgs = []string{"-config", path}
	s.Env = envOf(nil)
	_, err := s.Resolve()
	if err == nil {
		t.Fatal("Resolve accepted an integer for a string key")
	}
	if !strings.Contains(err.Error(), "must be a string") {
		t.Errorf("error = %q, want it to say the key must be a string", err)
	}
	if !strings.Contains(err.Error(), ":1") {
		t.Errorf("error = %q, want it to name the line", err)
	}
}

func TestRootHasNoEnvironmentFallback(t *testing.T) {
	_, s := newTestChain()
	s.RootArgs = nil
	s.Env = envOf(map[string]string{config.RootEnv: "/some/other.toml"})
	root, err := s.Resolve()
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if root.Path != "" {
		t.Errorf("root path = %q; %s supplied the config path and must never be consulted", root.Path, config.RootEnv)
	}
}

func TestParseRootFlagRejectsAnythingButConfig(t *testing.T) {
	if _, err := config.ParseRootFlag([]string{"-nope"}); err == nil {
		t.Error("ParseRootFlag accepted an unknown root flag")
	}
	if _, err := config.ParseRootFlag([]string{"stray"}); err == nil {
		t.Error("ParseRootFlag accepted a stray argument")
	}
	root, err := config.ParseRootFlag([]string{"-config", "/x.toml"})
	if err != nil || root.Path != "/x.toml" {
		t.Errorf("ParseRootFlag = %+v, %v", root, err)
	}
}

// A command's own -json-parsed-nowhere is a write to a set nobody reads; the flags
// are parsed on the SAME set the file was applied to, so the chain and the command
// cannot disagree.
func TestFlagsAndFileLandOnOneSet(t *testing.T) {
	path := writeFile(t, "backend = \"from-file\"\n")
	c, s := newTestChain()
	s.RootArgs = []string{"-config", path}
	s.Env = envOf(nil)
	var own string
	s.Flags = func(fs *flag.FlagSet) {
		s0 := s
		_ = s0
		fs.StringVar(&c.plain, "backend", "fake", "")
		fs.Var(&c.tracked, "auth", "")
		fs.Var(c.listed, "dns", "")
		fs.StringVar(&own, "json", "", "")
	}
	s.Args = []string{"-json=yes"}
	if _, err := s.Resolve(); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if own != "yes" {
		t.Errorf("-json = %q; a command flag parsed on the chain's set must be readable", own)
	}
	if c.plain != "from-file" {
		t.Errorf("backend = %q, want the file's value on the same set", c.plain)
	}
}

func TestAfterRunsLast(t *testing.T) {
	path := writeFile(t, "backend = \"from-file\"\n")
	c, s := newTestChain()
	s.RootArgs = []string{"-config", path}
	s.Env = envOf(nil)
	s.After = func(fs *flag.FlagSet) error {
		if c.plain != "from-file" {
			t.Errorf("After saw backend = %q; it must run after the whole chain", c.plain)
		}
		return nil
	}
	if _, err := s.Resolve(); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
}

// TestUsageErrPreservesCause pins that UsageErr wraps the underlying error with
// %w rather than swallowing it with %v, so callers can still match the cause
// with errors.Is/errors.As while also matching the usage sentinel.
func TestUsageErrPreservesCause(t *testing.T) {
	cause := errors.New("flag needs an argument")
	err := config.UsageErr(cause)
	if !errors.Is(err, config.UsageError) {
		t.Errorf("UsageErr(%v) does not match UsageError: %v", cause, err)
	}
	if !errors.Is(err, cause) {
		t.Errorf("UsageErr(%v) does not preserve the cause: %v", cause, err)
	}
	if !strings.Contains(err.Error(), cause.Error()) {
		t.Errorf("UsageErr(%v) message %q does not include the cause", cause, err)
	}
}

func TestUnparsedArgumentIsAUsageError(t *testing.T) {
	_, s := newTestChain()
	s.Args = []string{"stray"}
	s.Env = envOf(nil)
	_, err := s.Resolve()
	if err == nil {
		t.Fatal("Resolve accepted a stray argument")
	}
	if !strings.Contains(err.Error(), "unexpected argument") {
		t.Errorf("error = %q", err)
	}
}

func TestEnvUnlessSetHidesOnlySetFlags(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("auth", "", "")
	if err := fs.Parse([]string{"-auth=x"}); err != nil {
		t.Fatal(err)
	}
	env := config.EnvUnlessSet(fs, envOf(map[string]string{"AIBOXD_AUTH": "from-env"}), map[string]string{"auth": "AIBOXD_AUTH"})
	if v, ok := env("AIBOXD_AUTH"); ok {
		t.Errorf("AIBOXD_AUTH = %q, ok=%v; its flag was SET, so it must not be visible", v, ok)
	}
}
