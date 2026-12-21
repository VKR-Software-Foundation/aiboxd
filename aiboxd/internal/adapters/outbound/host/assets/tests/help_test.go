package tests

import (
	"bytes"
	"flag"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"aiboxd/internal/adapters/inbound/cli/ui"

	"aiboxd/internal/adapters/outbound/host/assets"
	"aiboxd/internal/adapters/outbound/host/assets/cli"
)

// This file pins `assets`'s help to the SAME man-page shape `aiboxd` prints,
// and pins the flag discoverability the operator needed on a live run.
//
// THE FAULTS these assertions exist for:
//
//  1. `assets help` printed Go's bare `flag` usage block: a hand-written
//     "usage:" line, a two-column list with a wrapped continuation, and no
//     NAME/SYNOPSIS/EXIT STATUS at all. That is the presentation the operator
//     already rejected once, on `aiboxd`.
//  2. `-all` was documented only inside `clean`'s own usage string, and Make has
//     no way to pass a subcommand flag. The operator typed `make assets-clean
//     ALL=1`, nothing happened, and the archives survived. A flag an operator
//     cannot discover is a flag that does not exist.
//
// Every assertion below is derived from the flag registrations or from the
// rendered text, never from a remembered list: a flag added to a subcommand is
// covered without editing this file.

// assetRootSections is the required section order of the root page. It is the
// same document shape as `aiboxd help`, minus the sections a provisioner has no
// use for (a COMMANDS block is there; RUN OPTIONS is not — `assets` has no
// daemon flags).
var assetRootSections = []string{
	"NAME", "SYNOPSIS", "DESCRIPTION", "COMMANDS", "GLOBAL OPTIONS",
	"EXIT STATUS", "EXAMPLES", "SEE ALSO",
}

// assetCommandSections is the required section order of every per-command page.
var assetCommandSections = []string{
	"NAME", "SYNOPSIS", "DESCRIPTION", "OPTIONS", "EXIT STATUS", "EXAMPLES", "SEE ALSO",
}

// run is the group's entry point under the name the tests were written against.
//
// It is a TEST FILE'S helper and not production code: `aiboxd assets` has exactly
// one entry point (Assets), and a second one shipped beside it would be the drift
// this restructure exists to remove. What the tests need is a way to call that one
// entry point with a captured argv, which is what this is.
func run(args []string, stdout, stderr io.Writer) int {
	return assets.Assets(args, stdout, stderr)
}

// TestAssetsHelpHasTheManPageSectionsInOrder is fault 1 stated as a measurement:
// `assets help` is a man page, and every section of one is present, in order.
//
// MUTATION: drop a header from the page (or emit the old bare flag block, which
// has none of them) → red, naming the missing section.
func TestAssetsHelpHasTheManPageSectionsInOrder(t *testing.T) {
	got := cli.Page("help")

	last := -1
	for _, header := range assetRootSections {
		at := sectionStart(got, header)
		if at < 0 {
			t.Fatalf("`assets help` has no %s section; a man page has: %s\n\n%s",
				header, strings.Join(assetRootSections, " / "), got)
		}
		if at <= last {
			t.Fatalf("the %s section is out of order; want %s\n\n%s",
				header, strings.Join(assetRootSections, " / "), got)
		}
		last = at
	}
}

// TestAssetsCommandPagesHaveTheManPageSectionsInOrder is the same for
// `<cmd> -h`, which is where an operator looks after reading the root page.
//
// MUTATION: render a subcommand's help with the old `usage: assets [global
// flags] cmd` block → red on the missing NAME.
func TestAssetsCommandPagesHaveTheManPageSectionsInOrder(t *testing.T) {
	for _, name := range []string{"fetch", "verify", "status", "clean"} {
		got := cli.Page(name)
		last := -1
		for _, header := range assetCommandSections {
			at := sectionStart(got, header)
			if at < 0 {
				t.Fatalf("`assets %s -h` has no %s section:\n\n%s", name, header, got)
			}
			if at <= last {
				t.Fatalf("`assets %s -h`: the %s section is out of order; want %s",
					name, header, strings.Join(assetCommandSections, " / "))
			}
			last = at
		}
	}
}

// TestAssetsRootPageNamesEveryCommand keeps COMMANDS tied to the dispatch table,
// so a command cannot be dispatched and undocumented.
//
// MUTATION: add a case to run()'s switch and not to the page's list → red.
func TestAssetsRootPageNamesEveryCommand(t *testing.T) {
	cmds := sectionBody(t, cli.Page("help"), "COMMANDS")
	for _, name := range []string{"fetch", "verify", "status", "clean", "help"} {
		if !strings.Contains(cmds, "  "+name+" ") {
			t.Errorf("the COMMANDS section does not name %q:\n%s", name, cmds)
		}
	}
}

// TestEverySubcommandFlagIsDocumentedOnItsOwnPage is fault 1's anti-drift half,
// derived from the ACTUAL flag.FlagSet each subcommand parses, never from a list
// here: register a flag on `fetch` and forget its page and this reds.
//
// The assertion reads the page's OPTIONS BLOCK, not the whole page. The looser
// version passed on prose: `-all` also appears in `clean`'s DESCRIPTION and
// EXAMPLES, so dropping its flag row left the page mentioning the name while no
// longer documenting the flag. Measuring the block is what makes the mutation
// visible.
//
// MUTATION: skip one flag inside the renderer (a name filter, or a `continue`) →
// red naming that flag and that page.
func TestEverySubcommandFlagIsDocumentedOnItsOwnPage(t *testing.T) {
	for name, fs := range cli.SubcommandFlagSets() {
		page := cli.Page(name)
		options := sectionBody(t, page, "OPTIONS")
		fs.VisitAll(func(f *flag.Flag) {
			if !strings.Contains(options, "-"+f.Name) {
				t.Errorf("`assets %s -h` does not document -%s in its OPTIONS block, although that "+
					"command registers it:\n%s", name, f.Name, page)
			}
		})
	}
}

// TestSubcommandOnlyFlagsAreNotOnTheRootPage is fault 2's first half: -force,
// -dry-run and -all belong to ONE command each. A page that lists them under
// GLOBAL OPTIONS is a page that will be pasted into a command that rejects them.
//
// MUTATION: render every subcommand's flags in the root's GLOBAL OPTIONS block
// (the drift the old shared usage string invited) → red for each of the three.
func TestSubcommandOnlyFlagsAreNotOnTheRootPage(t *testing.T) {
	root := cli.Page("help")
	options := sectionBody(t, root, "GLOBAL OPTIONS")

	for _, name := range []string{"force", "dry-run", "all"} {
		if strings.Contains(options, "-"+name) {
			t.Errorf("the root page's GLOBAL OPTIONS documents -%s, but it is a subcommand flag: "+
				"`assets -%s status` is a usage error.\n%s", name, name, options)
		}
	}
	// And no section of the root page claims otherwise.
	if strings.Contains(root, "-force") || strings.Contains(root, "-dry-run") {
		t.Errorf("the root page names -force/-dry-run, which only `fetch` accepts:\n%s", root)
	}
}

// TestEachSubcommandFlagAppearsOnItsOwnPageAndNowhereElse is the complement, and
// the assertion that made the operator's mistake visible: -all is on `clean`'s
// page, and on no other page.
//
// MUTATION: register -all on every subcommand (or render the union of flags on
// every page) → red on the "absent from" assertions.
func TestEachSubcommandFlagAppearsOnItsOwnPageAndNowhereElse(t *testing.T) {
	owner := map[string]string{"force": "fetch", "dry-run": "fetch", "all": "clean"}

	for flagName, ownerCmd := range owner {
		if !strings.Contains(cli.Page(ownerCmd), "-"+flagName) {
			t.Errorf("`assets %s -h` does not document -%s, its own flag:\n%s",
				ownerCmd, flagName, cli.Page(ownerCmd))
		}
		for _, other := range []string{"fetch", "verify", "status", "clean"} {
			if other == ownerCmd {
				continue
			}
			if strings.Contains(cli.Page(other), "-"+flagName) {
				t.Errorf("`assets %s -h` documents -%s, which belongs to `%s`:\n%s",
					other, flagName, ownerCmd, cli.Page(other))
			}
		}
	}
}

// TestCleanPageExplainsAllAndSaysItRemovesTheArchives is fault 2 stated as
// content, because the flag name alone is not the information the operator
// lacked: `-all` costs a 1 GiB download. The page must say that the flag is
// `clean`'s, and that it removes the input archives.
//
// MUTATION: drop the -all sentence from the page → red. Say "remove everything"
// without naming the archives (the consequence) → red, because that is the
// version that reads like `rm -rf`.
func TestCleanPageExplainsAllAndSaysItRemovesTheArchives(t *testing.T) {
	page := cli.Page("clean")

	for _, want := range []string{"-all", "archive"} {
		at := strings.Index(page, want)
		if at < 0 {
			t.Fatalf("`assets clean -h` does not mention %q; the flag's cost is exactly what a "+
				"reader is deciding on:\n%s", want, page)
		}
	}
	// The consequence, in the page's own words: the archives go, and the next
	// fetch therefore needs network.
	body := strings.ToLower(page)
	for _, want := range []string{"input archive", "network"} {
		if !strings.Contains(body, want) {
			t.Errorf("`assets clean -h` does not say %q, which is what -all costs:\n%s", want, page)
		}
	}
	// And that it is a FLAG OF THIS COMMAND, not a global setting: the whole
	// "make assets-clean ALL=1" confusion was make-vs-subcommand.
	if !strings.Contains(page, "clean -all") && !strings.Contains(page, "assets clean -all") {
		t.Errorf("`assets clean -h` never spells the invocation `clean -all`:\n%s", page)
	}
}

// TestRootExamplesContainCleanAll is the discoverability half of fault 2: an
// operator skimming the root page must see the dangerous form written out, next
// to the safe one, so the difference between them is visible where the decision
// is made.
//
// MUTATION: remove the `clean -all` example line → red.
func TestRootExamplesContainCleanAll(t *testing.T) {
	examples := sectionBody(t, cli.Page("help"), "EXAMPLES")
	if !strings.Contains(examples, "clean -all") {
		t.Errorf("the root page's EXAMPLES do not contain a `... clean -all` line; an operator "+
			"cannot discover it:\n%s", examples)
	}
	// The safe form must be there too, or the page teaches only the destructive
	// invocation.
	var sawClean, sawCleanAll bool
	for _, line := range strings.Split(examples, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasSuffix(line, "clean") {
			sawClean = true
		}
		if strings.HasSuffix(line, "clean -all") {
			sawCleanAll = true
		}
	}
	if !sawClean {
		t.Errorf("the root page's EXAMPLES never show the archive-keeping `clean`:\n%s", examples)
	}
	if !sawCleanAll {
		t.Errorf("the root page's EXAMPLES never show `clean -all` on its own line:\n%s", examples)
	}
}

// TestDirIsADocumentedGlobalOptionWithItsDefault: -dir is the ONE flag global to
// the binary, so it belongs in GLOBAL OPTIONS with its default shown — an
// operator who does not know the default does not know which tree they are
// reading.
//
// MUTATION: drop -dir from GLOBAL OPTIONS (or its default: line) → red.
func TestDirIsADocumentedGlobalOptionWithItsDefault(t *testing.T) {
	options := sectionBody(t, cli.Page("help"), "GLOBAL OPTIONS")
	if !strings.Contains(options, "-dir") {
		t.Fatalf("the root page's GLOBAL OPTIONS does not document -dir:\n%s", options)
	}
	if !strings.Contains(options, "default: assets") {
		t.Errorf("GLOBAL OPTIONS does not show -dir's default (`assets`), which is the one thing "+
			"that tells a reader which tree they are looking at:\n%s", options)
	}
}

// TestExitStatusMatchesWhatTheCodeReturns pins the EXIT STATUS block against the
// binary's actual returns, not against the doc comment: unknown command and flag
// errors exit 2, a failed status/fetch exits 1, success is 0.
//
// MUTATION: document "1 usage" (the natural guess) → red here AND red on the
// behaviour assertions below, which is the point: the page and the code are
// compared to each other.
func TestExitStatusMatchesWhatTheCodeReturns(t *testing.T) {
	block := sectionBody(t, cli.Page("help"), "EXIT STATUS")

	// What the code actually returns, observed, not read off a comment.
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"help", []string{"help"}, 0},
		{"dry run", []string{"-dir", t.TempDir(), "fetch", "-dry-run"}, 0},
		{"status of an empty tree", []string{"-dir", filepath.Join(t.TempDir(), "absent"), "status"}, 1},
		{"unknown command", []string{"wobble"}, 2},
		{"unknown flag", []string{"--nonesuch"}, 2},
	} {
		var stdout, stderr bytes.Buffer
		if got := run(tc.args, &stdout, &stderr); got != tc.want {
			t.Fatalf("test precondition: %s exited %d, want %d", tc.name, got, tc.want)
		}
		if !strings.Contains(block, "  "+itoa(tc.want)+"  ") {
			t.Errorf("the EXIT STATUS block does not document %d, which the code returns for %s:\n%s",
				tc.want, tc.name, block)
		}
	}
	// The three words, so a reader knows which is which without running it.
	for want, meaning := range map[string]string{
		"success":                "0",
		"failed":                 "1",
		"command line was wrong": "2",
	} {
		found := false
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), meaning+" ") && strings.Contains(line, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("EXIT STATUS does not say %s means %q:\n%s", meaning, want, block)
		}
	}
}

// TestBothBinariesLayoutOptionsThroughTheSharedRenderer is the "the renderer is
// actually shared" assertion the brief asks for, on this side of the package
// line: `assets`'s OPTIONS rows are laid out at a column computed INDEPENDENTLY
// here — the widest rendered label plus a two-space gutter, plus the block's
// two-space margin — and that number is the same one the page shows.
//
// The column is deliberately NOT asked of the ui package. Asking ui for its
// own column makes the test a tautology: a change inside ui moves both sides
// and the assertion stays green (observed — widening ui's gutter by one space
// left this test passing). Reading the labels back out of the rendered page and
// recomputing the arithmetic here means a divergence between the two binaries'
// layout and the shared rule is visible on both sides of the package line, which
// is the only form of the claim worth making.
//
// MUTATION: render `assets`'s options by any other means (Go's PrintDefaults, a
// local copy with a per-row column, or a gutter other than two spaces) → red.
func TestBothBinariesLayoutOptionsThroughTheSharedRenderer(t *testing.T) {
	for name, fs := range cli.SubcommandFlagSets() {
		var wantLabels []string
		fs.VisitAll(func(f *flag.Flag) {
			label := "-" + f.Name
			if ph := ui.ArgPlaceholder(f); ph != "" {
				label += " " + ph
			}
			wantLabels = append(wantLabels, label)
		})
		if len(wantLabels) == 0 {
			continue // a command with no flags renders no rows; its page is still checked elsewhere
		}

		widest := 0
		for _, l := range wantLabels {
			if len(l) > widest {
				widest = len(l)
			}
		}
		want := 2 + widest + 2 // the block's margin, the label, its gutter

		var gotLabels []string
		for _, line := range strings.Split(cli.Page(name), "\n") {
			if !strings.HasPrefix(line, "  -") {
				continue
			}
			at := descriptionColumn(line)
			if at < 0 {
				continue
			}
			label := strings.TrimSpace(line[2:at])
			gotLabels = append(gotLabels, label)
			if at != want {
				t.Errorf("`assets %s -h`: %q starts its description at column %d, but the shared "+
					"layout rule (two-space margin, widest label, two-space gutter) puts it at %d",
					name, label, at, want)
			}
		}
		// And every registered flag is one of the rows: the block is the
		// registration, not a subset of it.
		if strings.Join(gotLabels, ",") != strings.Join(wantLabels, ",") {
			t.Errorf("`assets %s -h` renders OPTIONS rows %v, but the command registers %v",
				name, gotLabels, wantLabels)
		}
	}
}

// TestNoRenderedLineExceedsTheWrapColumn is the defect the man page exists to fix:
// a line past the column has been left unwrapped.
//
// MUTATION: leave a description inline so it wraps, or widen the column by
// returning an unwrapped paragraph → red.
func TestNoRenderedLineExceedsTheWrapColumn(t *testing.T) {
	for _, page := range []string{"help", "fetch", "verify", "status", "clean"} {
		for _, line := range strings.Split(cli.Page(page), "\n") {
			if len(line) > ui.WrapColumn {
				t.Errorf("`assets %s -h` has a %d-character line (wrap column %d): %q",
					page, len(line), ui.WrapColumn, line)
			}
		}
	}
}

// TestEveryCommandRendersOnePageFunction is the "all three entry points share the
// page" requirement: `assets help`, `assets <cmd> -h` and usage-on-error must emit
// byte-identical text for the same page. Writing the page twice is how a help text
// starts disagreeing with itself.
//
// MUTATION: print a hand-written usage string on the error path (the old
// behaviour: `usage: assets [global flags] fetch` from parseSub, and the
// `usageText` constant elsewhere) → red, because the three texts differ.
func TestEveryCommandRendersOnePageFunction(t *testing.T) {
	for _, name := range []string{"fetch", "verify", "status", "clean"} {
		var helpOut, errOut bytes.Buffer

		if code := run([]string{name, "-h"}, &helpOut, new(bytes.Buffer)); code != 0 {
			t.Fatalf("`assets %s -h` exited %d", name, code)
		}
		// A usage error on that command: the page, plus the one-line reason.
		if code := run([]string{"-dir", t.TempDir(), name, "-nonesuch"}, new(bytes.Buffer), &errOut); code != 2 {
			t.Fatalf("`assets %s -nonesuch` exited %d, want 2", name, code)
		}

		page := cli.Page(name)
		if helpOut.String() != page {
			t.Errorf("`assets %s -h` is not the command's page:\ngot:\n%s\nwant:\n%s",
				name, helpOut.String(), page)
		}
		if !strings.Contains(errOut.String(), page) {
			t.Errorf("the usage error for `%s` does not carry the same page:\ngot:\n%s\nwant page:\n%s",
				name, errOut.String(), page)
		}
	}

	// And the root: `assets help`, a bare `assets` (help on stdout, exit 0),
	// and an unknown command (usage error on stderr, exit 2) all print the
	// root page.
	root := cli.Page("help")
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"help", []string{"help"}, 0},
		{"no subcommand", nil, 0},
		{"unknown command", []string{"wobble"}, 2},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(tc.args, &stdout, &stderr); code != tc.want {
			t.Fatalf("`assets %v` exited %d, want %d", tc.args, code, tc.want)
		}
		out := stdout.String()
		if tc.want != 0 {
			out = stderr.String()
		}
		if !strings.Contains(out, root) {
			t.Errorf("`assets %v` does not print the root page:\ngot:\n%s", tc.args, out)
		}
	}
}

// --- helpers -------------------------------------------------------------------

// subcommandFlagSets is the flag set each subcommand PARSES, built by the same
// function the command itself uses, so the documented flags are derived from the
// registrations rather than restated. A new subcommand has to be added here
// (because commandPageFor looks it up) and TestAssetsRootPageNamesEveryCommand
// fails if the page and this list diverge.

// descriptionColumn is the index where a row's description starts: the first run
// of two or more spaces after the indent, past the end of the run. -1 means the
// line has no description column (a heading).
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

// sectionHeadersInOrder is every section header an assets page can carry, used to
// bound a section body.
var sectionHeadersInOrder = []string{
	"NAME", "SYNOPSIS", "DESCRIPTION", "COMMANDS", "GLOBAL OPTIONS",
	"OPTIONS", "EXIT STATUS", "EXAMPLES", "SEE ALSO",
}

// sectionStart is the offset of a section header at the start of a line, or -1.
func sectionStart(page, header string) int {
	if strings.HasPrefix(page, header+"\n") {
		return 0
	}
	if i := strings.Index(page, "\n"+header+"\n"); i >= 0 {
		return i + 1
	}
	return -1
}

// sectionBody is the text between a section's header and the next section header.
func sectionBody(t *testing.T, page, header string) string {
	t.Helper()
	at := sectionStart(page, header)
	if at < 0 {
		t.Fatalf("no %s section in:\n%s", header, page)
	}
	body := page[at+len(header)+1:]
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

// itoa is strconv.Itoa without the import, for the three exit codes.
func itoa(n int) string {
	if n < 0 {
		return "-" + itoa(-n)
	}
	if n < 10 {
		return string(rune('0' + n))
	}
	return itoa(n/10) + string(rune('0'+n%10))
}

// discard is an io.Writer that keeps nothing, for the streams a test does not
// inspect.
var discard io.Writer = io.Discard
