package tests

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/testhelp"
	"flag"
	"strings"
	"testing"
)

// defaultFakeBackend is the value -backend takes when it is not passed.
//
// It is asserted by VALUE here and not by reading a variable back, because the
// gate this protects is `make conformance`: the Makefile starts the binary as
//
//	"$bin" -http 127.0.0.1:$port
//
// with no -backend at all, and the SDK driver then runs against the scripted
// doubles. A default that drifted to "real" would make that run either fail
// startup (assets missing) or boot a real VM, and the 8/8 that proves the wire
// layer would stop proving it — silently, because the driver cannot tell which
// backend served it.
const defaultFakeBackend = "fake"

// TestBackendFlagDefaultsToFake pins the default and its help text.
//
// The help text is asserted because the default is only defensible if it says
// WHY: a reader who finds `fake` and no explanation will "fix" it. The words
// checked are the ones that carry the reason ("conformance", "doubles"); the
// full text is not pinned, so it can be reworded as long as the reason stays.
func TestBackendFlagDefaultsToFake(t *testing.T) {
	fs := options.NewFlagSet()
	opts := options.RegisterFlags(fs)
	if got := opts.Backend(); got != defaultFakeBackend {
		t.Fatalf("default -backend = %q, want %q; `make conformance` passes no -backend and "+
			"must keep testing the wire layer against the scripted doubles", got, defaultFakeBackend)
	}

	f := fs.Lookup("backend")
	if f == nil {
		t.Fatal("no -backend flag registered")
	}
	if f.DefValue != defaultFakeBackend {
		t.Errorf("-backend DefValue = %q, want %q", f.DefValue, defaultFakeBackend)
	}
	help := strings.ToLower(f.Usage)
	for _, want := range []string{"fake", "real"} {
		if !strings.Contains(help, want) {
			t.Errorf("-backend help does not name %q; the OPTIONS line must say what the "+
				"flag chooses. Full help: %q", want, f.Usage)
		}
	}
	// The default is deliberate, and the page must say so: the renderer puts
	// "default: fake" on its own aligned line, and `run -h` states WHY in its
	// REAL BACKEND options.Section. An OPTIONS phrase cannot carry a reason, so the
	// reason is asserted where an operator actually reads it.
	rows := testhelp.OptionRowsByFlag(t, testhelp.RootHelp(t))
	row, ok := rows["backend"]
	if !ok {
		t.Fatal("-backend is not documented on the root page")
	}
	if strings.Contains(row.Desc, "default:") || strings.Contains(row.Desc, "(default") {
		t.Errorf("-backend's OPTIONS line carries its default inline (%q); it belongs on "+
			"the default: line", row.Desc)
	}
	if !strings.Contains(testhelp.RootHelp(t), "default: "+defaultFakeBackend) {
		t.Errorf("the root page does not show %q on a default: line; an operator cannot "+
			"tell what happens with no flag", "default: "+defaultFakeBackend)
	}
	runHelp := options.RunUsage()
	prose := strings.ToLower(testhelp.SectionBody(t, runHelp, "REAL BACKEND"))
	for _, want := range []string{"conformance", "default"} {
		if !strings.Contains(prose, want) {
			t.Errorf("run -h's REAL BACKEND options.Section does not mention %q; a default that is "+
				"not explained is a default somebody flips:\n%s", want, prose)
		}
	}
}

// newFlagSet in production (cli.go) is the empty set; the tests need one extra
// thing on it, so this is the test-side constructor that used to be the only one.
//
// It registers the SAME -gid-policy declaration the binary does. The earlier form
// registered a bare fs.String and was never applied to the options.Options, so a
// -gid-policy on this set was parsed and discarded; with the real declaration, a
// test that measures "which rung won" gets the same answer main does.
func newTestFlagSet() *flag.FlagSet {
	fs := options.NewFlagSet()
	options.RegisterGIDPolicyFlag(fs, &options.GIDPolicyValue{})
	return fs
}

// TestBackendFlagRejectsAnUnknownValue: a typo is a refusal, not a fallback.
// This is the same rule as -gid-policy (kernel.ParseUserGroupPolicy): an
// unparsable flag must not silently become the default it was meant to replace.
func TestBackendFlagRejectsAnUnknownValue(t *testing.T) {
	fs := options.NewFlagSet()
	opts := options.RegisterFlags(fs)
	if err := fs.Parse([]string{"-backend=reall"}); err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if err := opts.Validate(); err == nil {
		t.Fatal("-backend=reall was accepted; a typo must fail startup, not pick a backend")
	} else if !strings.Contains(err.Error(), "reall") {
		t.Errorf("error %q does not name the rejected value", err)
	}
}
