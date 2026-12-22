package tests

import (
	"errors"
	"flag"
	"slices"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/options"
)

func execFlagSet() *flag.FlagSet {
	fs := options.NewFlagSet()
	fs.String("dns", "", "resolver")
	fs.Bool("q", false, "quiet")
	return fs
}

// TestLastPositionalWithCollectsNameInAnyOrder: the NAME is the one positional
// token in the head, no matter whether flags precede or follow it. In particular
// a flag's space-separated value must never be mistaken for the NAME.
func TestLastPositionalWithCollectsNameInAnyOrder(t *testing.T) {
	for _, tc := range []struct {
		name     string
		head     []string
		wantName string
		wantRest []string
	}{
		{"name before value flag", []string{"sb-1", "-dns", "not-an-ip"}, "sb-1", []string{"-dns", "not-an-ip"}},
		{"value flag before name", []string{"-dns", "not-an-ip", "sb-1"}, "sb-1", []string{"-dns", "not-an-ip"}},
		{"equals flag and bool after name", []string{"-dns=not-an-ip", "sb-1", "-q"}, "sb-1", []string{"-dns=not-an-ip", "-q"}},
		{"bool before name", []string{"-q", "sb-1"}, "sb-1", []string{"-q"}},
		{"name only", []string{"sb-1"}, "sb-1", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name, rest, err := options.LastPositionalWith(execFlagSet(), tc.head)
			if err != nil {
				t.Fatalf("LastPositionalWith(%v): %v", tc.head, err)
			}
			if name != tc.wantName {
				t.Errorf("name = %q, want %q", name, tc.wantName)
			}
			if !slices.Equal(rest, tc.wantRest) {
				t.Errorf("rest = %v, want %v", rest, tc.wantRest)
			}
		})
	}
}

// TestLastPositionalWithReportsAMissingFlagValue: a value-taking flag with no
// following token is a usage error naming the flag, not a silently dropped flag.
func TestLastPositionalWithReportsAMissingFlagValue(t *testing.T) {
	for _, head := range [][]string{{"sb-1", "-dns"}, {"-dns"}} {
		_, _, err := options.LastPositionalWith(execFlagSet(), head)
		if err == nil {
			t.Fatalf("LastPositionalWith(%v) accepted a flag with no value", head)
		}
		if !errors.Is(err, options.ErrUsage) {
			t.Errorf("LastPositionalWith(%v) error %v is not a usage error", head, err)
		}
		if !strings.Contains(err.Error(), "flag needs an argument: -dns") {
			t.Errorf("LastPositionalWith(%v) error %q does not name the missing flag value", head, err)
		}
	}
}

// TestLastPositionalWithRefusesASecondPositional: an exec head names exactly one
// sandbox; a second positional is a usage error rather than silently dropping
// the first.
func TestLastPositionalWithRefusesASecondPositional(t *testing.T) {
	_, _, err := options.LastPositionalWith(execFlagSet(), []string{"sb-1", "sb-2"})
	if err == nil {
		t.Fatal("LastPositionalWith accepted two positionals")
	}
	if !errors.Is(err, options.ErrUsage) {
		t.Errorf("error %v is not a usage error", err)
	}
	for _, want := range []string{"sb-2", "NAME"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

// TestSplitExecArgsWithFlagsLiftsTheNameBeforeTrailingFlags: `NAME -flag value --`
// must yield the NAME and leave the flag in the head for parsing.
func TestSplitExecArgsWithFlagsLiftsTheNameBeforeTrailingFlags(t *testing.T) {
	args := []string{"sb-1", "-dns", "not-an-ip", "--", "/bin/true"}
	name, argv, head, err := options.SplitExecArgsWithFlags(args, "exec", execFlagSet(),
		"aiboxd exec", "aiboxd exec NAME -- CMD [ARG...]")
	if err != nil {
		t.Fatalf("SplitExecArgsWithFlags(%v): %v", args, err)
	}
	if name != "sb-1" {
		t.Errorf("name = %q, want sb-1", name)
	}
	if !slices.Equal(argv, []string{"/bin/true"}) {
		t.Errorf("argv = %v, want [/bin/true]", argv)
	}
	if !slices.Equal(head, []string{"-dns", "not-an-ip"}) {
		t.Errorf("head = %v, want [-dns not-an-ip]", head)
	}
}

// TestSplitExecArgsWithFlagsAcceptsDoubleDashHAsHelp: --h asks for the page and
// therefore does not require the `--` command separator.
func TestSplitExecArgsWithFlagsAcceptsDoubleDashHAsHelp(t *testing.T) {
	name, argv, head, err := options.SplitExecArgsWithFlags([]string{"--h"}, "exec", execFlagSet(),
		"aiboxd exec", "aiboxd exec NAME -- CMD [ARG...]")
	if err != nil {
		t.Fatalf("SplitExecArgsWithFlags(--h): %v", err)
	}
	if name != "" || argv != nil {
		t.Errorf("--h split into name=%q argv=%v, want empty", name, argv)
	}
	if !slices.Equal(head, []string{"--h"}) {
		t.Errorf("head = %v, want [--h]", head)
	}
}

// TestSplitExecLineSplitsQuotedCommandLines: whitespace separates tokens,
// single and double quotes group them, backslash escapes outside quotes and
// inside double quotes, adjacent segments concatenate, and an empty quoted
// argument is preserved. No variable, glob or command expansion happens.
func TestSplitExecLineSplitsQuotedCommandLines(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		want []string
	}{
		{"spaces", "/bin/sh -c true", []string{"/bin/sh", "-c", "true"}},
		{"tabs and newlines", "/bin/sh\t-c\ntrue", []string{"/bin/sh", "-c", "true"}},
		{"single quotes", `/bin/sh -c 'echo hello world'`, []string{"/bin/sh", "-c", "echo hello world"}},
		{"double quotes", `/bin/sh -c "echo hello world"`, []string{"/bin/sh", "-c", "echo hello world"}},
		{"escaped double quote inside double quotes", `/bin/sh -c "echo \"hi\""`, []string{"/bin/sh", "-c", `echo "hi"`}},
		{"escaped backslash inside double quotes", `/bin/sh -c "a\\b"`, []string{"/bin/sh", "-c", `a\b`}},
		{"backslash outside quotes", `echo hello\ world`, []string{"echo", "hello world"}},
		{"backslash literal inside single quotes", `'a\b'`, []string{`a\b`}},
		{"adjacent quoted and unquoted", `foo"bar baz"'qux'`, []string{"foobar bazqux"}},
		{"empty double quoted arg", `a "" b`, []string{"a", "", "b"}},
		{"empty single quoted arg", `a '' b`, []string{"a", "", "b"}},
		{"only empty quoted arg", `""`, []string{""}},
		{"no expansion", `echo $HOME *`, []string{"echo", "$HOME", "*"}},
		{"empty input", "", nil},
		{"whitespace only", "  \t\n ", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := options.SplitExecLine(tc.line)
			if err != nil {
				t.Fatalf("SplitExecLine(%q): %v", tc.line, err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("SplitExecLine(%q) = %#v, want %#v", tc.line, got, tc.want)
			}
		})
	}
}

// TestSplitExecLineReportsMalformedInput: an unterminated quote or a trailing
// backslash is a descriptive error, never a silently truncated argv.
func TestSplitExecLineReportsMalformedInput(t *testing.T) {
	for _, tc := range []struct {
		name string
		line string
		want []string
	}{
		{"unterminated single quote", `/bin/sh -c 'oops`, []string{"unterminated", "single"}},
		{"unterminated double quote", `/bin/sh -c "oops`, []string{"unterminated", "double"}},
		{"trailing backslash", `/bin/sh -c \`, []string{"backslash"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := options.SplitExecLine(tc.line)
			if err == nil {
				t.Fatalf("SplitExecLine(%q) = %#v, want an error", tc.line, got)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("SplitExecLine(%q) error %q does not mention %q", tc.line, err, want)
				}
			}
		})
	}
}

func TestWantsHelpRecognisesAllHelpSpellings(t *testing.T) {
	for _, a := range []string{"-h", "--h", "-help", "--help"} {
		if !options.WantsHelp([]string{a}) {
			t.Errorf("WantsHelp([%q]) = false, want true", a)
		}
	}
	if options.WantsHelp([]string{"--", "-h"}) {
		t.Error("WantsHelp matched a help flag after the -- separator")
	}
}
