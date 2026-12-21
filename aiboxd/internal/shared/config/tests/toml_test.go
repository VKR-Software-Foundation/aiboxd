package tests

import (
	"strings"
	"testing"

	"aiboxd/internal/shared/config"
)

// These tests pin the SUBSET the config file supports, against the package that
// owns it. Before the split they lived in package main and ran only through
// resolveConfig, so the parser and the chain were tested by the same assertion and
// a parser that accepted a bad line could be masked by a chain that rejected it
// later. This is the parser alone.

func parse(t *testing.T, body string) (*config.Doc, error) {
	t.Helper()
	return config.Parse("test.toml", strings.NewReader(body))
}

func TestParseAcceptsTheDocumentedSubset(t *testing.T) {
	doc, err := parse(t, `
# a comment
backend = "fake"          # trailing comment, # inside "a#b" is not one
mem = 512
dns = ["192.0.2.1", "198.51.100.2"]
escaped = "a\tb\nc\"d\\e"

[log]
file = "/var/log/aiboxd.log"
`)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if doc.Top["backend"].Str != "fake" {
		t.Errorf("backend = %q, want fake", doc.Top["backend"].Str)
	}
	if doc.Top["mem"].Int != 512 {
		t.Errorf("mem = %d, want 512", doc.Top["mem"].Int)
	}
	if got := doc.Top["dns"].Array; len(got) != 2 || got[0] != "192.0.2.1" || got[1] != "198.51.100.2" {
		t.Errorf("dns = %v", got)
	}
	if want := "a\tb\nc\"d\\e"; doc.Top["escaped"].Str != want {
		t.Errorf("escaped = %q, want %q", doc.Top["escaped"].Str, want)
	}
	if doc.Tables[config.LogTable][config.LogFileKey].Str != "/var/log/aiboxd.log" {
		t.Errorf("log.file = %q", doc.Tables[config.LogTable][config.LogFileKey].Str)
	}
}

// The parser is STRICT on purpose: every one of these is an error naming the line,
// because a typo that falls back to a default is how a daemon starts against the
// wrong directory.
func TestParseRejectsEverythingOutsideTheSubset(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"empty file", "# only a comment\n\n", "holds no settings"},
		{"no equals", "backend \"fake\"\n", "is not a `key = value` line"},
		{"bad key", "back end = \"x\"\n", "is not a bare key"},
		{"unterminated string", "backend = \"fake\n", "unterminated string"},
		{"literal string", "backend = 'fake'\n", "literal strings"},
		{"inline table", "backend = {a = 1}\n", "inline tables"},
		{"open array", "dns = [\"a\"\n", "must be closed"},
		{"non-string element", "dns = [1]\n", "is not a string"},
		{"trailing text", "backend = \"x\" junk\n", "trailing"},
		{"empty value", "backend =\n", "empty value"},
		{"unsupported value", "backend = fake\n", "not a value this file supports"},
		{"nested table", "[a.b]\n", "nested table"},
		{"root table", "[]\n", "cannot be reopened"},
		{"malformed header", "[log\n", "malformed table header"},
		{"duplicate table", "[log]\n[log]\n", "duplicate table"},
		{"duplicate key", "a = \"x\"\na = \"y\"\n", "duplicate key"},
		{"sign with no digits", "n = -\n", "not a value this file supports"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := parse(t, c.body)
			if err == nil {
				t.Fatalf("Parse accepted %q", c.body)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %q, want it to mention %q", err, c.want)
			}
		})
	}
}

// A bool is PARSED rather than refused so that an unknown key holding one is
// reported as "unknown key", not "unsupported value": the difference is the
// operator's whole diagnosis.
func TestParseAcceptsBooleansSoAnUnknownKeyIsBlamed(t *testing.T) {
	doc, err := parse(t, "watch = true\n")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if v := doc.Top["watch"]; v.Kind != config.KindBool || !v.Bool {
		t.Errorf("watch = %+v, want a bool true", v)
	}
}

// Errors carry the LINE, because "line 4" with no filename is not actionable in a
// tree of config files.
func TestParseErrorsNameTheFileAndTheLine(t *testing.T) {
	_, err := parse(t, "backend = \"fake\"\nmem = lots\n")
	if err == nil {
		t.Fatal("Parse accepted a bad integer")
	}
	if !strings.Contains(err.Error(), "test.toml:2") {
		t.Errorf("error = %q, want it to name test.toml:2", err)
	}
}

func TestValueTextIsWhatAFlagWouldBeGiven(t *testing.T) {
	cases := []struct {
		v    config.Value
		want string
	}{
		{config.Value{Kind: config.KindString, Str: "s"}, "s"},
		{config.Value{Kind: config.KindInt, Int: -3}, "-3"},
		{config.Value{Kind: config.KindArray, Array: []string{"a", "b"}}, "a,b"},
		{config.Value{Kind: config.KindBool, Bool: true}, "true"},
	}
	for _, c := range cases {
		if got := c.v.Text(); got != c.want {
			t.Errorf("Text() = %q, want %q", got, c.want)
		}
	}
}

// ParseDecimal is exported and called directly, so an empty string must be an
// error rather than a panic on raw[0].
func TestParseDecimalRejectsEmptyInsteadOfPanicking(t *testing.T) {
	if _, err := config.ParseDecimal(""); err == nil {
		t.Fatal("ParseDecimal(\"\") returned no error")
	}
}

// The accepted range is the signed 32-bit range: 2147483648 used to slip past the
// 1<<31 bound and was returned as a positive int64.
func TestParseDecimalIsLimitedToTheSigned32BitRange(t *testing.T) {
	for in, want := range map[string]int64{
		"0":           0,
		"42":          42,
		"+42":         42,
		"-1":          -1,
		"2147483647":  2147483647,
		"-2147483648": -2147483648,
	} {
		got, err := config.ParseDecimal(in)
		if err != nil {
			t.Errorf("ParseDecimal(%q): %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("ParseDecimal(%q) = %d, want %d", in, got, want)
		}
	}
	for _, in := range []string{"2147483648", "-2147483649", "99999999999"} {
		if got, err := config.ParseDecimal(in); err == nil {
			t.Errorf("ParseDecimal(%q) = %d, want an out-of-range error", in, got)
		}
	}
	if v, err := config.ParseValue("2147483648"); err == nil {
		t.Errorf("ParseValue accepted the out-of-range integer as %+v", v)
	}
}

func TestValidateLogFileRequiresAbsoluteOnlyWhenSet(t *testing.T) {
	if err := config.ValidateLogFile(""); err != nil {
		t.Errorf("an empty log path is stderr and must be fine: %v", err)
	}
	if err := config.ValidateLogFile("relative.log"); err == nil {
		t.Error("a relative log path must be refused: it moves with the working directory")
	}
	if err := config.ValidateLogFile("/var/log/aiboxd.log"); err != nil {
		t.Errorf("an absolute log path must be accepted: %v", err)
	}
}
