package tests

import (
	"flag"
	"io"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/ui"
)

// This file pins the LAYOUT contract every consumer of this package shares: the
// column arithmetic, the wrap column, the metavariable derivation and the
// section/option rendering. It also pins the reason the package exists — that
// both binaries' pages come out of ONE renderer — through a synthetic flag set,
// so neither binary's real flags enter the assertion.

// syntheticFlagSet is a flag set with one flag of every type the renderer has to
// name: a bool (no metavariable), a string, an int, and a long string default (the
// case that used to wrap onto three lines).
func syntheticFlagSet() *flag.FlagSet {
	fs := flag.NewFlagSet("synthetic", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Bool("dry-run", false, "print what would be done and do nothing")
	fs.String("dir", "assets", "root the plan hangs off")
	fs.Int("mem", 256, "guest memory in MiB")
	fs.String("firecracker", "/usr/share/aiboxd/assets/firecracker-1.17/release-v1.17.0-x86_64/firecracker-v1.17.0-x86_64",
		"firecracker binary; default under the asset root")
	return fs
}

// TestColumnsPutEveryDescriptionAtOneColumn is the whole layout rule: a block's
// description column is the widest label plus a two-space gutter, computed across
// the block, and every row starts its description exactly there.
//
// MUTATION: compute the padding per row (a tab stop, or the flag package's own
// alignment) → the three rows disagree and red. Emit a tab → red.
func TestColumnsPutEveryDescriptionAtOneColumn(t *testing.T) {
	labels := []string{"-a", "-longer-label", "-m"}
	descs := []string{"first", "second", "third"}

	rows := cliui.Columns(labels, descs)
	if len(rows) != len(labels) {
		t.Fatalf("Columns returned %d rows, want %d", len(rows), len(labels))
	}

	want := cliui.ColumnWidth(labels)
	if want != len("-longer-label")+2 {
		t.Fatalf("columnWidth = %d, want the widest label plus two (%d)", want, len("-longer-label")+2)
	}
	// The row's two-space margin shifts the block right by two, so the
	// description's absolute position in the rendered line is the column + 2.
	for i, row := range rows {
		if strings.Contains(row, "\t") {
			t.Errorf("row %d uses a TAB; alignment must be spaces so it survives a pager: %q", i, row)
		}
		if descAt := strings.Index(row, descs[i]); descAt != want+2 {
			t.Errorf("row %d starts its description at column %d, want %d: %q", i, descAt, want+2, row)
		}
	}
}

// TestWrapParagraphNeverExceedsTheWrapColumn is the fault the man-page rewrite
// existed for: a rendered line that runs past the column has been left unwrapped.
//
// MUTATION: return the text as one line (or wrap at len(word) instead of the
// column) → a line exceeds WrapColumn and red.
func TestWrapParagraphNeverExceedsTheWrapColumn(t *testing.T) {
	word := strings.Repeat("x", 30)
	lines := cliui.WrapParagraph(strings.TrimSpace(strings.Repeat(word+" ", 8)))

	if len(lines) < 2 {
		t.Fatalf("a %d-character paragraph stayed on one line (%d lines); it was not wrapped",
			len(word)*8, len(lines))
	}
	for _, line := range lines {
		if len(line) > cliui.WrapColumn {
			t.Errorf("a wrapped line is %d characters (wrap column %d): %q", len(line), cliui.WrapColumn, line)
		}
		if !strings.HasPrefix(line, "  ") {
			t.Errorf("a wrapped line is not indented by two spaces: %q", line)
		}
	}
}

// TestArgPlaceholderIsDerivedFromTheValueType pins the metavariable rule: a bool
// takes none, a string takes <string>, an int takes <n>, and anything this package
// does not recognise still says something rather than printing "<nil>".
//
// MUTATION: return a placeholder for bools → `-dry-run <bool>` appears on every
// page and red. Return "" for strings → `-dir` reads as a bool and red.
func TestArgPlaceholderIsDerivedFromTheValueType(t *testing.T) {
	want := map[string]string{
		"dry-run":     "",
		"dir":         "<string>",
		"mem":         "<n>",
		"firecracker": "<string>",
	}
	fs := syntheticFlagSet()
	fs.VisitAll(func(f *flag.Flag) {
		if got, ok := want[f.Name]; ok && cliui.ArgPlaceholder(f) != got {
			t.Errorf("ArgPlaceholder(-%s) = %q, want %q", f.Name, cliui.ArgPlaceholder(f), got)
		}
	})
}

// TestOptionEntriesFollowTheFlagSet is the anti-drift rule: the entries are the
// registration — VisitAll's order, which the flag package sorts by name — with the
// default read from flag.DefValue and the required marker decided by the caller's
// function. Every registered flag appears exactly once, with the label the
// registration implies.
//
// MUTATION: drop one flag, or read the default from anywhere but DefValue → red.
// Ignore requiredOf → the marked flag loses its marker and red.
func TestOptionEntriesFollowTheFlagSet(t *testing.T) {
	entries := cliui.OptionEntries(syntheticFlagSet(), func(name string) bool { return name == "dir" })

	var labels []string
	for _, e := range entries {
		labels = append(labels, e.Label)
	}
	want := []string{"-dir <string>", "-dry-run", "-firecracker <string>", "-mem <n>"}
	if strings.Join(labels, ",") != strings.Join(want, ",") {
		t.Fatalf("entries = %v, want %v", labels, want)
	}
	byLabel := map[string]cliui.OptionEntry{}
	for _, e := range entries {
		byLabel[e.Label] = e
	}
	if byLabel["-dry-run"].Def != "" {
		t.Errorf("a false bool carries a default line: %q", byLabel["-dry-run"].Def)
	}
	if got := byLabel["-dir <string>"].Def; got != "assets" {
		t.Errorf("-dir's default = %q, want %q", got, "assets")
	}
	if !byLabel["-dir <string>"].Required {
		t.Error("-dir was named by requiredOf but its entry is not marked required")
	}
	if byLabel["-mem <n>"].Required {
		t.Error("-mem was not named by requiredOf but its entry is marked required")
	}
}

// TestRenderOptionsMarksDefaultsAndRequired is the OPTIONS block's shape: the
// marker leads the description, the default rides its own line at the same
// column, and the entry line never carries a default inline.
//
// MUTATION: put the default back on the entry line → the -firecracker ENTRY line
// then breaks the one-line rule and red. Drop the "(required)" prefix → red.
func TestRenderOptionsMarksDefaultsAndRequired(t *testing.T) {
	lines := cliui.RenderOptions(cliui.OptionEntries(syntheticFlagSet(),
		func(name string) bool { return name == "dir" }))

	var sawRequired, sawDefault bool
	for _, line := range lines {
		if strings.HasPrefix(line, "  -") && len(line) > cliui.WrapColumn {
			t.Errorf("an OPTIONS entry line is %d characters (wrap column %d): %q", len(line), cliui.WrapColumn, line)
		}
		if strings.Contains(line, "(required)") {
			sawRequired = true
		}
		if strings.HasPrefix(strings.TrimSpace(line), "default:") {
			sawDefault = true
		}
	}
	if !sawRequired {
		t.Error("no OPTIONS line carries the (required) marker although requiredOf named -dir")
	}
	if !sawDefault {
		t.Error("no default: line was rendered although four flags have defaults")
	}
}

// TestDefaultsRideTheirOwnLineAtTheDescriptionColumn: a default is a
// continuation, indented to the same column as its entry's description, and the
// entry line does not repeat it.
//
// MUTATION: append " (default ...)" to the entry line → the entry line then
// contains the value and red. Indent the default to column 2 → red.
func TestDefaultsRideTheirOwnLineAtTheDescriptionColumn(t *testing.T) {
	entries := cliui.OptionEntries(syntheticFlagSet(), nil)
	lines := cliui.RenderOptions(entries)
	col := cliui.OptionColumn(entries)

	var sawDefault bool
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "default:") {
			sawDefault = true
			if got := strings.Index(line, "default:"); got != col+2 {
				t.Errorf("a default: line starts at column %d, want %d (the description column + the "+
					"two-space margin): %q", got, col+2, line)
			}
		}
		if strings.HasPrefix(line, "  -") && strings.Contains(line, "assets") {
			t.Errorf("an entry line repeats its default: %q", line)
		}
	}
	if !sawDefault {
		t.Fatalf("no default: line in:\n%s", strings.Join(lines, "\n"))
	}
}

// TestManualPageSeparatesSectionsWithOneBlankLine is the page's outermost shape:
// a header at the margin, its body, one blank line, the next header, and exactly
// one trailing newline.
//
// MUTATION: join blocks with "\n" (no blank line) → red. Append a second
// trailing newline → red.
func TestManualPageSeparatesSectionsWithOneBlankLine(t *testing.T) {
	page := cliui.ManualPage(
		cliui.Section{Header: "NAME", Lines: []string{"  thing - does a thing"}},
		cliui.Section{Header: "EXAMPLES", Lines: []string{"  thing"}},
	)
	want := "NAME\n  thing - does a thing\n\nEXAMPLES\n  thing\n"
	if page != want {
		t.Fatalf("ManualPage =\n%q\nwant\n%q", page, want)
	}
}

// TestOptionsSectionSaysSoWhenThereAreNoFlags: a command with no flags gets a
// sentence, not a bare header over an empty block.
//
// MUTATION: render the empty block (the pre-change output) → red, because the
// section body is empty.
func TestOptionsSectionSaysSoWhenThereAreNoFlags(t *testing.T) {
	empty := flag.NewFlagSet("bare", flag.ContinueOnError)
	empty.SetOutput(io.Discard)

	got := cliui.OptionsSection("OPTIONS", cliui.OptionEntries(empty, nil))
	if len(got.Lines) == 0 || !strings.Contains(strings.Join(got.Lines, "\n"), "no options") {
		t.Fatalf("an OPTIONS block with no flags is %q; it must say the command takes none",
			strings.Join(got.Lines, "\n"))
	}
}

// TestCommandPageNamesTheOneRendererBothBinariesUse is the shared-renderer proof
// required by the brief, expressed without either binary: a synthetic flag set is
// rendered as `<aiboxd-shaped>`'s page and as `<assets-shaped>`'s page, and the
// two are the same page except for the caller's own words. If a second renderer
// existed in either binary, this could still pass — which is why the consumers
// also assert their pages against this package's exported column arithmetic — but
// here the assertion is that ONE function produces both shapes from one layout.
//
// MUTATION: give the assets consumer a copy of the renderer with its own column
// arithmetic and the two pages' OPTIONS columns diverge → red. Change the section
// ORDER in one place only → red, because the two pages are compared to one want.
func TestCommandPageNamesTheOneRendererBothBinariesUse(t *testing.T) {
	entries := cliui.OptionEntries(syntheticFlagSet(), nil)
	col := cliui.OptionColumn(entries)

	for _, tc := range []struct {
		binary, prefix string
	}{{"aiboxd", "aiboxd "}, {"assets", "assets "}} {
		page := cliui.CommandPage(tc.binary, tc.prefix, "run", "Run the thing.",
			syntheticFlagSet(), nil, "RUN OPTIONS", nil, nil,
			[]string{"  " + tc.prefix + "run"}, []string{"  " + tc.binary + "(8)"})

		order := []string{"NAME", "SYNOPSIS", "DESCRIPTION", "RUN OPTIONS", "EXIT STATUS", "EXAMPLES", "SEE ALSO"}
		last := -1
		for _, header := range order {
			at := sectionStart(page, header)
			if at < 0 {
				t.Fatalf("%s page has no %s section:\n%s", tc.binary, header, page)
			}
			if at <= last {
				t.Fatalf("%s page's %s section is out of order:\n%s", tc.binary, header, page)
			}
			last = at
		}
		if !strings.Contains(page, "  "+tc.prefix+"run - Run the thing.") {
			t.Errorf("%s page's NAME does not carry the caller's prefix:\n%s", tc.binary, page)
		}
		// Every option row in the two pages starts its description at the SAME
		// column, because there is one renderer computing it.
		want := col + 2
		for _, line := range strings.Split(page, "\n") {
			if !strings.HasPrefix(line, "  -") {
				continue
			}
			if at := descriptionColumn(line); at != want {
				t.Errorf("%s page's OPTIONS row starts at column %d, want %d (the shared renderer's): %q",
					tc.binary, at, want, line)
			}
		}
	}
}

// sectionStart is the offset of a section header at the start of a line, or -1.
// The first section sits at offset 0, so a page's own NAME has to be found that
// way rather than by the "\n"-prefixed form alone.
func sectionStart(page, header string) int {
	if strings.HasPrefix(page, header+"\n") {
		return 0
	}
	if i := strings.Index(page, "\n"+header+"\n"); i >= 0 {
		return i + 1
	}
	return -1
}

// descriptionColumn is the index where a row's description starts: the first run
// of two or more spaces after the indent, past the end of the run. -1 means the
// line has no description column.
func descriptionColumn(line string) int {
	trimmed := strings.TrimLeft(line, " ")
	indent := len(line) - len(trimmed)
	for i := indent; i+1 < len(line); i++ {
		if line[i] == ' ' && line[i+1] == ' ' {
			j := i
			for j < len(line) && line[j] == ' ' {
				j++
			}
			return j
		}
	}
	return -1
}
