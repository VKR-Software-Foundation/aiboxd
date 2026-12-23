package devcmd

import (
	"fmt"
	"io"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/ui"
)

// This file is the `dev` group's dispatch: a verb table, a group page, and the
// three lines of help policy. It is sdkcmd's shape, because a group of a binary
// is a group however many verbs it holds.
//
// THE VERBS ARE DATA. The table is what makes a third verb a row rather than an
// edit to dispatch, and its keys are what the group page and the completion
// tables are asserted against.

// devVerbs is the group's table: a name and the body. The bodies are assigned in
// init() for the reason sdkcmd's table states: a function value inside a
// package-level literal creates an initialization cycle as soon as the function
// transitively reads this package's own tables (the usage text does).
var devVerbs = map[string]func([]string, io.Writer, io.Writer) int{}

func init() {
	devVerbs["check"] = CheckCmd
	devVerbs["conformance"] = ConformanceCmd
}

// devVerbOrder is the order the group page lists them in, and the order
// completion offers them.
var devVerbOrder = []string{"check", "conformance"}

// devVerbSummary is each verb's one-line description, shared by the group page
// and the tests that check one against the other.
var devVerbSummary = map[string]string{
	"check":       "run the fast local gate (fmt vet test test-demo check-protos layout-guard cover)",
	"conformance": "run the real @vercel/sandbox SDK against aiboxd end to end",
}

// VerbNames is the group's verbs in page order, for the completion tables.
func VerbNames() []string { return append([]string(nil), devVerbOrder...) }

// GroupUsage is `aiboxd dev help`: the group's page.
func GroupUsage() string {
	labels := make([]string, 0, len(devVerbOrder))
	descs := make([]string, 0, len(devVerbOrder))
	for _, name := range devVerbOrder {
		labels = append(labels, name)
		descs = append(descs, devVerbSummary[name])
	}
	return options.ManualPage(
		options.Section{Header: "NAME", Lines: []string{
			"  aiboxd dev - run the repository's local gates without make",
		}},
		options.Section{Header: "SYNOPSIS", Lines: []string{
			"  aiboxd dev VERB [OPTIONS]",
		}},
		options.Section{Header: "DESCRIPTION", Lines: ui.WrapParagraph(
			"The gates this repository must never regress on, run by the binary rather " +
				"than by a Makefile: `make check` is `aiboxd dev check` and `make " +
				"conformance` is `aiboxd dev conformance`, with the same steps in the " +
				"same order and the same exit codes. Each verb stops at its first " +
				"failing step, so a red run names the step that broke. The tool " +
				"binaries and the repository directories are group flags: they answer " +
				"to the AIBOXD_DEV_* environment variables and, last, to defaults that " +
				"match the Makefile.")},
		options.Section{Header: "COMMANDS", Lines: ui.Columns(labels, descs)},
		options.Section{Header: "OPTIONS", Lines: ui.RenderOptions(ui.OptionEntries(GroupFlagSet(), nil))},
		options.Section{Header: "EXIT STATUS", Lines: options.ExitStatusLines()},
		options.Section{Header: "EXAMPLES", Lines: []string{
			"  aiboxd dev check",
			"  aiboxd dev check -floor 83",
			"  aiboxd dev conformance -ldflags \"-X aiboxd/internal/adapters/inbound/cli/versioncmd.Version=0.1.0\"",
		}},
		options.Section{Header: "SEE ALSO", Lines: []string{"  aiboxd(8)"}},
	)
}

// Run is `aiboxd dev`: the group's entry in the dispatch table.
//
// The -h policy is sdkcmd's: help wins, but only after the group's flags are
// parsed, so `aiboxd dev -h` prints the page and `aiboxd dev -nonesuch` is a
// usage error rather than a group page.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || isHelp(args[0]) {
		fmt.Fprint(stdout, GroupUsage())
		return options.ExitOK
	}
	verb := args[0]
	run, ok := devVerbs[verb]
	if !ok {
		fmt.Fprintf(stderr, "aiboxd: no such dev verb %q\n\n", verb)
		fmt.Fprint(stderr, GroupUsage())
		return options.ExitUsage
	}
	return run(args[1:], stdout, stderr)
}

// isHelp reports whether arg asks for a page.
func isHelp(arg string) bool {
	switch arg {
	case "-h", "-help", "--help", "help":
		return true
	}
	return false
}
