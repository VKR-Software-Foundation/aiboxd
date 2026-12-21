package tests

import (
	rootcli "aiboxd/internal/adapters/inbound/cli"
	"aiboxd/internal/adapters/inbound/cli/options"
	"flag"
	"strings"
	"testing"
)

// This file pins the RENDERED help text against the flag registrations: the
// structural facts that must hold no matter how the wording changes. help_man_test.go
// pins the page SHAPE (options.Section names, order, defaults on their own line); this file
// pins the two invariants that outlive a rewrite — every registered flag is
// documented, and the text stays terse and free of the old emphasis style.

// maxOptionDescription is the budget for the text after an OPTIONS line's column.
// A one-line man page's OPTIONS entry is a phrase, not a sentence with a reason in
// it; anything longer belongs in a prose options.Section or the README.
const maxOptionDescription = 60

// renderedHelp is the binary's own top-level help, exactly as `aiboxd help`
// prints it.
func renderedHelp(t *testing.T) string {
	t.Helper()
	return rootcli.RenderRootHelp(newRootFlagSet(), newRunFlagSet(t))
}

// TestEveryCommandPageHasExitStatus pins that a command's EXIT STATUS block is
// never EMPTY.
//
// The renderer takes the block as a parameter, so a page that passes nil in its
// place still prints the HEADER — an empty options.Section that reads as "this command
// exits no particular way" while the binary exits 0, 1 and 2. `run -h` shipped
// that way, which is what this test is for: the block is a SPECIFICATION, and a
// page that omits it is stating that there is nothing to specify.
//
// MUTATION: pass nil where commandPage passes options.ExitStatusLines() -> red, because
// the block is present but empty.
func TestEveryCommandPageHasExitStatus(t *testing.T) {
	pages := map[string]string{
		"root":   renderedHelp(t),
		"run -h": options.RunUsage(),
	}
	// Only the pages that RENDER the block. `help -h` is a short USAGE page with
	// no EXIT STATUS options.Section at all, which is a different statement from a page
	// that prints the header and then nothing.
	for cmd := range rootcli.Commands {
		if !rootcli.Commands[cmd].Group && cmd != "help" {
			pages[cmd+" -h"] = rootcli.Commands[cmd].Usage()
		}
	}
	for what, page := range pages {
		if strings.TrimSpace(sectionBody(t, page, "EXIT STATUS")) == "" {
			t.Errorf("%s has an EXIT STATUS header and no codes under it:\n%s", what, page)
		}
	}
}

// optionText is a row's description: the text after the shared description column,
// with the "(required)" marker and the "default:" line's prefix removed.
func optionText(line string) string {
	at := descriptionColumn(line)
	if at < 0 || at > len(line) {
		return strings.TrimSpace(line)
	}
	return strings.TrimSpace(line[at:])
}

// TestOptionDescriptionsAreOneTerseLine pins the length budget, the absence of
// prose punctuation, and the absence of the emphasis-by-capitals the old text used.
//
// MUTATION: re-add a multi-sentence justification to one flag's description (the
// length and the full-stop check both catch it) → red. Write "DELIBERATELY" or a
// prose "REQUIRED" in an OPTIONS line → red. Put an em dash inside an OPTIONS
// line → red.
func TestOptionDescriptionsAreOneTerseLine(t *testing.T) {
	got := renderedHelp(t)

	for _, header := range []string{"GLOBAL OPTIONS", "RUN OPTIONS"} {
		body := sectionBody(t, got, header)
		if strings.TrimSpace(body) == "" {
			t.Fatalf("the %s options.Section is empty:\n%s", header, got)
		}
		for _, line := range strings.Split(body, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "default:") {
				continue // blank, or a default: line, which is a value
			}
			// An entry line starts at the two-space margin with its flag. A
			// continuation is indented past that: the renderer never emits one,
			// so meeting one means an entry line was wrapped.
			if !strings.HasPrefix(line, "  -") {
				t.Fatalf("an OPTIONS entry wraps onto a continuation line in %s; keep it "+
					"to one line: %q\n%s", header, line, body)
			}
			desc := optionText(line)
			desc = strings.TrimPrefix(desc, "(required) ")

			if n := len([]rune(desc)); n > maxOptionDescription {
				t.Errorf("an OPTIONS description is %d characters, budget %d: %q",
					n, maxOptionDescription, desc)
			}
			for _, banned := range []string{"DELIBERATELY", "REQUIRED", "MANDATORY",
				"\u2014", "\u2013", " -- "} {
				if strings.Contains(desc, banned) {
					t.Errorf("an OPTIONS description contains %q, which does not belong in "+
						"a man-page OPTIONS line: %q", banned, desc)
				}
			}
			if strings.Contains(desc, ". ") || strings.HasSuffix(desc, ".") {
				t.Errorf("an OPTIONS description is more than one clause (it ends a "+
					"sentence or contains one): %q", desc)
			}
		}
	}
}

// TestEveryRegisteredFlagIsDocumented derives the expected OPTIONS entries from
// the flag.FlagSet itself, so a newly registered flag cannot be silently
// undocumented: the renderer and the registration are compared, not the renderer
// and a list somebody remembered to update.
//
// MUTATION: skip one flag inside the renderer (a name missing from its filter, or
// a bare `continue` for -cache-dir) → red, naming that flag.
func TestEveryRegisteredFlagIsDocumented(t *testing.T) {
	got := renderedHelp(t)
	documented := sectionBody(t, got, "GLOBAL OPTIONS") + "\n" + sectionBody(t, got, "RUN OPTIONS")

	// The root page documents the root's flags and every setting `run` takes:
	// together they are the binary's whole flag surface.
	for _, fs := range []*flag.FlagSet{newRootFlagSet(), newRunFlagSet(t)} {
		fs.VisitAll(func(f *flag.Flag) {
			if !strings.Contains(documented, "-"+f.Name+" ") &&
				!strings.Contains(documented, "-"+f.Name+"\n") {
				t.Errorf("-%s is registered but absent from the OPTIONS sections:\n%s",
					f.Name, documented)
			}
		})
	}
}

// TestRunHelpIsOnlyItsOwnOptions pins the per-command help: it is the command's
// own RUN OPTIONS, not the root's GLOBAL OPTIONS. A reader who asks about `run`
// must not be handed the whole binary's manual.
//
// MUTATION: return the root's page from `run -h` (the GLOBAL OPTIONS block then
// appears) → red.
func TestRunHelpIsOnlyItsOwnOptions(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "run", "-h")
	if code != options.ExitOK {
		t.Fatalf("run -h exited %d, want 0 (stderr %q)", code, stderr)
	}
	if stderr != "" {
		t.Errorf("run -h wrote to stderr: %q", stderr)
	}
	if !strings.HasPrefix(stdout, "NAME\n") {
		t.Errorf("run -h does not start with a NAME options.Section: %q", firstLine(stdout))
	}
	for _, want := range []string{"\nRUN OPTIONS\n", "\nEXIT STATUS\n", "\nEXAMPLES\n"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("run -h has no %q options.Section:\n%s", strings.TrimSpace(want), stdout)
		}
	}
	// -config is the ROOT's flag: it belongs in GLOBAL OPTIONS, not here.
	if strings.Contains(stdout, "-config <string>") {
		t.Errorf("run -h documents -config as a run option, but it is the root's:\n%s", stdout)
	}
	if !strings.Contains(stdout, "-backend") {
		t.Errorf("run -h does not document its own -backend flag:\n%s", stdout)
	}
}

// TestRootHelpNamesEveryCommand keeps the COMMANDS options.Section tied to the dispatch
// table, so a command cannot be dispatched and undocumented.
//
// MUTATION: add a command to `commands` and not to the renderer's list → red.
func TestRootHelpNamesEveryCommand(t *testing.T) {
	got := renderedHelp(t)
	cmds := sectionBody(t, got, "COMMANDS")
	for name := range rootcli.Commands {
		if !strings.Contains(cmds, " "+name+" ") {
			t.Errorf("the COMMANDS options.Section does not name %q:\n%s", name, cmds)
		}
	}
	if !strings.Contains(cmds, " help ") {
		t.Errorf("the COMMANDS options.Section does not name the help pseudo-command:\n%s", cmds)
	}
}

// sectionStart is the offset of a options.Section header at the start of a line, or -1.
func sectionStart(help, header string) int {
	if strings.HasPrefix(help, header+"\n") {
		return 0
	}
	if i := strings.Index(help, "\n"+header+"\n"); i >= 0 {
		return i + 1
	}
	return -1
}

// sectionHeadersInOrder is every options.Section header, used to bound a options.Section body.
var sectionHeadersInOrder = []string{
	"NAME", "SYNOPSIS", "DESCRIPTION", "COMMANDS", "GLOBAL OPTIONS",
	"RUN OPTIONS", "CHECKS", "REAL BACKEND", "EXIT STATUS", "EXAMPLES", "SEE ALSO",
}

// sectionBody is the text between a options.Section's header and the next options.Section header.
func sectionBody(t *testing.T, help, header string) string {
	t.Helper()
	at := sectionStart(help, header)
	if at < 0 {
		t.Fatalf("no %s options.Section in:\n%s", header, help)
	}
	body := help[at+len(header)+1:]
	// The next options.Section starts at a blank-line-separated header. Searching for
	// "\n"+h+"\n" and keeping the SMALLEST match is what bounds the body; a
	// header that does not occur returns -1 and is skipped.
	next := len(body)
	for _, other := range sectionHeadersInOrder {
		if other == header {
			continue
		}
		if i := sectionStart(body, other); i >= 0 && i < next {
			next = i
		}
	}
	return strings.TrimRight(body[:next], "\n")
}

// TestNonRunCommandPagesOmitRequiredMarkers: "(required)" is a claim about the
// daemon's serving mode, which only the root and `run` pages describe. Every
// other command page must omit the marker.
func TestNonRunCommandPagesOmitRequiredMarkers(t *testing.T) {
	for name, cmd := range rootcli.Commands {
		if name == "run" {
			continue
		}
		if page := cmd.Usage(); strings.Contains(page, "(required)") {
			t.Errorf("%s -h marks a flag (required); only the root and run pages describe "+
				"the serving mode:\n%s", name, page)
		}
	}

	runPage := rootcli.Commands["run"].Usage()
	body := sectionBody(t, runPage, "RUN OPTIONS")
	for _, name := range []string{"chroot-base", "cache-dir", "auth-token"} {
		prefix := "  -" + name + " "
		found := false
		for _, line := range strings.Split(body, "\n") {
			if !strings.HasPrefix(line, prefix) {
				continue
			}
			found = true
			if !strings.Contains(line, "(required)") {
				t.Errorf("run -h does not mark -%s (required): %q", name, line)
			}
		}
		if !found {
			t.Errorf("run -h does not document -%s", name)
		}
	}
}

// TestRootHelpDescriptionWarnsThatSandboxDevIsNotTheDaemonPath pins the warning
// a reader needs before choosing the group.
func TestRootHelpDescriptionWarnsThatSandboxDevIsNotTheDaemonPath(t *testing.T) {
	body := sectionBody(t, renderedHelp(t), "DESCRIPTION")
	if !strings.Contains(body, options.RootSummary) {
		t.Errorf("DESCRIPTION dropped the root summary %q:\n%s", options.RootSummary, body)
	}
	flat := strings.Join(strings.Fields(body), " ")
	const want = "The sandbox-dev group is an in-process fake backend and is not the daemon path; " +
		"use aiboxd sandbox or the top-level daemon verbs for a real daemon."
	if !strings.Contains(flat, want) {
		t.Errorf("DESCRIPTION does not carry the sandbox-dev warning %q:\n%s", want, body)
	}
}

// TestRootConfigFlagDescriptionAllowsEitherSide pins the root flag's wording:
// -config is accepted before or after the command.
func TestRootConfigFlagDescriptionAllowsEitherSide(t *testing.T) {
	f := options.RootFlagSet().Lookup("config")
	if f == nil {
		t.Fatal("RootFlagSet has no -config flag")
	}
	const want = "TOML settings file; before or after the command"
	if f.Usage != want {
		t.Errorf("-config description = %q, want %q", f.Usage, want)
	}
}

// newRunFlagSet is the `run` command's own flag set, as the binary builds it.
func newRunFlagSet(t *testing.T) *flag.FlagSet {
	t.Helper()
	fs := options.NewFlagSet()
	options.RegisterFlags(fs)
	return fs
}

// newRootFlagSet is the root's own flag set: -config alone.
func newRootFlagSet() *flag.FlagSet {
	return options.RootFlagSet()
}
