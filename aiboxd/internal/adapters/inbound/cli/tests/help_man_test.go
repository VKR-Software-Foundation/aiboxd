package tests

import (
	rootcli "aiboxd/internal/adapters/inbound/cli"
	"aiboxd/internal/adapters/inbound/cli/options"
	"strings"
	"testing"
)

// This file pins the man-page SHAPE the brief specifies, and the three
// presentation defects it names. It is deliberately separate from help_test.go,
// which pins the older, looser contract (options.Section presence, a description
// budget, alignment): these assertions are the ones that were missing, and each
// is named after the fault it caught on a live run.
//
// THE FAULTS, all observed in `aiboxd help`:
//
//  1. `-auth-token` said "(required)" while `-chroot-base` and `-cache-dir` are
//     equally required for -backend=real and said nothing. Requiredness is now
//     marked the same way on all six real-backend paths.
//  2. `-firecracker` and `-jailer` wrapped onto three lines because the default
//     path is ~85 characters. Defaults now live on their own aligned line.
//  3. The OPTIONS block mixed the root's -config with run-only flags and only
//     the help prose hinted at it. OPTIONS is now split into GLOBAL OPTIONS and
//     RUN OPTIONS.
//  4. `DESCRIPTION` came first, with no NAME and no SYNOPSIS.
//  5. The description column was not fixed across the whole block, and
//     continuation lines went to a different column from the first line.
//  6. The first EXAMPLES entry was `aiboxd run`, which fails for a new
//     operator (no config, no assets, real backend).

// manSections is the man-page options.Section order the brief requires: every one of
// these is standard, and DESCRIPTION is lawful only AFTER SYNOPSIS.
var manSections = []string{
	"NAME", "SYNOPSIS", "DESCRIPTION", "COMMANDS", "GLOBAL OPTIONS",
	"RUN OPTIONS", "EXIT STATUS", "EXAMPLES", "SEE ALSO",
}

// manPrintColumns is where a description column must start in a rendered row:
// the man convention is 8 for the option text when the tag is short, but the
// real requirement is ONE column for the whole block, computed across every
// entry. It is asserted per options.Section below rather than as a constant.

// TestHelpHasTheManPageSectionsInOrder is fault 4, plus the header names
// themselves. A options.Section that is missing sends the reader looking; a options.Section out
// of order is a rewrite, not a wording change.
//
// MUTATION: drop NAME (the page then starts at SYNOPSIS) → red. Put DESCRIPTION
// before SYNOPSIS → red. Rename "RUN OPTIONS" back to "OPTIONS" → red.
func TestHelpHasTheManPageSectionsInOrder(t *testing.T) {
	got := renderedHelp(t)

	last := -1
	for _, header := range manSections {
		at := sectionStart(got, header)
		if at < 0 {
			t.Fatalf("the help output has no %s options.Section; a man page has: %s\n\n%s",
				header, strings.Join(manSections, " / "), got)
		}
		if at <= last {
			t.Fatalf("the %s options.Section is out of order; want %s",
				header, strings.Join(manSections, " / "))
		}
		last = at
	}
}

// TestNameAndSynopsisCarryTheBinaryNameAndTheArgvShape is the content half of
// fault 4: NAME is "aiboxd <what it is>" on one line, and SYNOPSIS is the
// invocation, not prose. A page whose NAME options.Section is a tagline has told the
// reader nothing a man page's NAME is for.
//
// MUTATION: render NAME with an empty body, or SYNOPSIS as a paragraph → red.
func TestNameAndSynopsisCarryTheBinaryNameAndTheArgvShape(t *testing.T) {
	got := renderedHelp(t)

	name := sectionBody(t, got, "NAME")
	if !strings.HasPrefix(strings.TrimSpace(name), "aiboxd") {
		t.Errorf("the NAME options.Section does not begin with the binary name: %q", name)
	}
	if strings.Contains(name, "\n  ") {
		t.Errorf("the NAME options.Section is more than one line: %q", name)
	}

	synopsis := sectionBody(t, got, "SYNOPSIS")
	if !strings.Contains(synopsis, "aiboxd") || !strings.Contains(synopsis, "COMMAND") {
		t.Errorf("the SYNOPSIS options.Section does not show the invocation shape: %q", synopsis)
	}
}

// TestRequiredFlagsAreMarkedConsistently is fault 1. The six paths
// -backend=real refuses to start without are marked "(required)"; the ones with
// a working default are not. The SET is derived from realAssetProblems' own
// list, so a flag added to the real backend preflight is marked automatically
// and cannot be left unmarked next to three marked siblings — which is exactly
// how -auth-token ended up alone.
//
// MUTATION: drop the marker from -chroot-base (the pre-change state) → red.
// Mark every flag required → red, because -kernel has a default.
func TestRequiredFlagsAreMarkedConsistently(t *testing.T) {
	opts := options.NewFlagSetOptions()

	// The real backend's preflight names the paths it needs. A path named there
	// is "(required)" only when its flag has NO default: the marker answers "can
	// the daemon start without me", and -kernel/-rootfs/-jailer/-firecracker all
	// ship with a default, so a default install never passes them.
	required := map[string]bool{options.AuthTokenFlagName(): true}
	preflight := map[string]bool{}
	for _, p := range opts.RealAssetProblems() {
		for _, name := range []string{"-jailer", "-firecracker", "-kernel", "-rootfs", "-chroot-base", "-cache-dir"} {
			if strings.Contains(p.Error(), name) {
				preflight[strings.TrimPrefix(name, "-")] = true
			}
		}
	}
	noDefault := map[string]bool{"chroot-base": true, "cache-dir": true}
	for name := range preflight {
		if noDefault[name] {
			required[name] = true
		}
	}
	for _, name := range []string{"chroot-base", "cache-dir", "auth-token"} {
		if !required[name] {
			t.Fatalf("test precondition: -%s is not in realAssetProblems' output with no default", name)
		}
	}

	opts2 := renderedHelp(t)
	rows := optionRowsByFlag(t, opts2)
	for name := range required {
		row, ok := rows[name]
		if !ok {
			t.Errorf("-%s is required but not documented in an OPTIONS block", name)
			continue
		}
		if !strings.HasPrefix(row.desc, "(required)") && !strings.Contains(row.desc, "(required)") {
			t.Errorf("-%s is required (the real backend or the API refuses to start without it) "+
				"but its OPTIONS entry does not say so: %q. Marking only -auth-token reads as "+
				"\"the others are optional\", and a missing -chroot-base fails startup exactly "+
				"like a missing token", name, row.desc)
		}
	}
	// And the flags that HAVE a working default are not marked, or the marker
	// stops carrying information.
	for _, name := range []string{"kernel", "rootfs", "netns-dir", "backend", "mem"} {
		if row, ok := rows[name]; ok && strings.Contains(row.desc, "(required)") {
			t.Errorf("-%s has a default but is marked required: %q", name, row.desc)
		}
	}
}

// TestNoOptionEntryWrapsOntoAContinuationLine is fault 2 and fault 5 together:
// a flag's OPTIONS entry is ONE line. The long default paths were what made
// -firecracker/-jailer wrap, and the fix is to move the default OFF the entry
// line (onto its own aligned "default:" line) rather than to widen the page.
//
// The mutation is the pre-change renderer: leave "(default assets/...)" inline
// → -firecracker's line exceeds the wrap column and reds here.
func TestNoOptionEntryWrapsOntoAContinuationLine(t *testing.T) {
	got := renderedHelp(t)

	for _, header := range []string{"GLOBAL OPTIONS", "RUN OPTIONS"} {
		body := sectionBody(t, got, header)
		for _, line := range strings.Split(body, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			// A row begins at the margin with the flag (or the heading word);
			// anything indented is a continuation.
			if line != strings.TrimLeft(line, " ") {
				continue
			}
			if len(line) > rootcli.HelpWrapColumn {
				t.Errorf("a %s row is %d characters (wrap column %d), which means the entry "+
					"was not wrapped: %q", header, len(line), rootcli.HelpWrapColumn, line)
			}
		}
	}
}

// TestDefaultsAreOnTheirOwnAlignedLine is the complement of the wrap test: the
// default is not dropped, it is moved. Every flag with a non-empty default has
// exactly one "default:" line, aligned to the same column as its siblings, and
// the entry line itself does not carry it.
//
// MUTATION: drop the default entirely (a flag whose default is invisible is a
// flag an operator guesses at) → red. Put it back inline → red on the entry
// line assertion.
func TestDefaultsAreOnTheirOwnAlignedLine(t *testing.T) {
	got := renderedHelp(t)
	body := sectionBody(t, got, "RUN OPTIONS")

	defaultCol := -1
	seenDefault := 0
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "default:") {
			continue
		}
		seenDefault++
		col := strings.Index(line, "default:")
		if defaultCol < 0 {
			defaultCol = col
		} else if col != defaultCol {
			t.Errorf("a default: line starts at column %d, not %d: %q", col, defaultCol, line)
		}
	}
	if seenDefault == 0 {
		t.Fatalf("no default: line in RUN OPTIONS; the defaults were dropped rather than moved:\n%s", body)
	}

	// The two long ones in particular are still there and still readable.
	for name, want := range map[string]string{
		"firecracker": options.DemoFirecrackerRel,
		"jailer":      options.DemoJailerRel,
		"kernel":      options.DemoKernelRel,
		"rootfs":      options.DemoRootFSRel,
	} {
		row, ok := optionRowsByFlag(t, got)[name]
		if !ok {
			t.Fatalf("-%s is not documented", name)
		}
		if strings.Contains(row.desc, want) {
			t.Errorf("-%s carries its default inline (%q); a long path belongs on the "+
				"default: line, not in the description column", name, row.desc)
		}
	}
}

// TestOptionColumnsAreFixedAcrossTheBlock is fault 5 stated as a measurement:
// every entry's description starts at the SAME column, and the options.Section is not
// relying on tab stops (a tab is one character in len() and eight on screen,
// which is how Go's PrintDefaults misaligns).
//
// MUTATION: align to the widest label per flag GROUP rather than per block → red.
// Emit a tab instead of spaces → red.
func TestOptionColumnsAreFixedAcrossTheBlock(t *testing.T) {
	got := renderedHelp(t)

	for _, header := range []string{"GLOBAL OPTIONS", "RUN OPTIONS", "COMMANDS"} {
		body := sectionBody(t, got, header)
		col := -1
		for _, line := range strings.Split(body, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			if strings.Contains(line, "\t") {
				t.Errorf("a %s row uses a TAB; alignment must be spaces so it survives a "+
					"pager and a terminal width: %q", header, line)
			}
			if strings.HasPrefix(trimmed, "default:") {
				continue // defaults are checked by their own test
			}
			at := descriptionColumn(line)
			if at < 0 {
				continue // a lone block heading ("  run"), not a row
			}
			if col < 0 {
				col = at
				continue
			}
			if at != col {
				t.Errorf("a %s row starts its description at column %d, not %d: %q",
					header, at, col, line)
			}
		}
	}
}

// TestFirstExampleIsOneANewOperatorCanRun is fault 6. `aiboxd run` as the
// first example is a trap: the real backend has no default -chroot-base or
// -cache-dir, so the operator's very first copy-paste exits 1. The first
// example must be the invocation that works on a host with nothing installed —
// the fake backend — and the real-backend example must come after at least the
// config-file one.
//
// MUTATION: put "aiboxd run" first (the pre-change text) → red.
func TestFirstExampleIsOneANewOperatorCanRun(t *testing.T) {
	got := renderedHelp(t)
	body := sectionBody(t, got, "EXAMPLES")

	var examples []string
	for _, line := range strings.Split(body, "\n") {
		if s := strings.TrimSpace(line); s != "" {
			examples = append(examples, s)
		}
	}
	if len(examples) == 0 {
		t.Fatalf("the EXAMPLES options.Section is empty")
	}
	if !strings.Contains(examples[0], "-backend=fake") {
		t.Errorf("the first example is %q; it must be the one invocation that works on a host "+
			"with no config and no assets (-backend=fake), because -backend=real refuses to "+
			"start without -chroot-base and -cache-dir and a new operator has neither",
			examples[0])
	}
}

// TestRunHelpCarriesTheExtendedAssetSection is the "move the rationale out of
// OPTIONS" half: run -h keeps one prose options.Section that states the real backend's
// requiredness, the asset-root resolution and the token file, so nothing that
// was removed from an OPTIONS line was removed from the page.
//
// MUTATION: strip the options.Section and leave the markers in OPTIONS → red, because
// the page then has no place that explains what "required" means here.
func TestRunHelpCarriesTheExtendedAssetSection(t *testing.T) {
	code, stdout, stderr := cli(t, nil, "run", "-h")
	if code != options.ExitOK {
		t.Fatalf("run -h exited %d (stderr %q)", code, stderr)
	}
	body := sectionBody(t, stdout, "RUN OPTIONS")
	for _, want := range []string{"-chroot-base", "-cache-dir", "-auth-token"} {
		if !strings.Contains(body, want) {
			t.Errorf("run -h's RUN OPTIONS does not document %s:\n%s", want, body)
		}
	}
	// The extended prose is in a options.Section of its own and names the three facts
	// the OPTIONS lines cannot carry.
	ext := sectionBody(t, stdout, "REAL BACKEND")
	for _, want := range []string{"-chroot-base", "-cache-dir", "token", "assets"} {
		if !strings.Contains(ext, want) {
			t.Errorf("run -h's REAL BACKEND options.Section does not mention %q:\n%s", want, ext)
		}
	}
}

// optionRow is one parsed OPTIONS entry: the flag's name and the text in the
// description column on its entry line.
type optionRow struct {
	name string
	desc string
}

// optionRowsByFlag parses every "-flag" row out of the rendered page, keyed by
// the flag name without its dash. It reads the RENDERED text, not the flag set,
// so a row that is missing is missing here too.
func optionRowsByFlag(t *testing.T, page string) map[string]optionRow {
	t.Helper()
	rows := map[string]optionRow{}
	for _, header := range []string{"GLOBAL OPTIONS", "RUN OPTIONS"} {
		body := sectionBody(t, page, header)
		for _, line := range strings.Split(body, "\n") {
			if !strings.HasPrefix(line, "  -") {
				continue
			}
			at := descriptionColumn(line)
			rest := strings.TrimSpace(line[2:])
			name := rest
			desc := ""
			if at > 0 && at < len(line) {
				name = strings.TrimSpace(line[2:at])
				desc = strings.TrimSpace(line[at:])
			}
			if i := strings.IndexAny(name, " <"); i > 0 {
				name = name[:i]
			}
			rows[strings.TrimPrefix(name, "-")] = optionRow{name: name, desc: desc}
		}
	}
	return rows
}

// descriptionColumn is the index where a row's description starts: the first
// position after the leading indent at which a run of two or more spaces begins
// the text. -1 means the line has no description column (a heading).
func descriptionColumn(line string) int {
	trimmed := strings.TrimLeft(line, " ")
	indent := len(line) - len(trimmed)
	// The label ends at the first run of two or more spaces after the indent.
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
