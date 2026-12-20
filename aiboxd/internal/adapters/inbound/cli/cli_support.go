package cli

import (
	"flag"
	"io"

	"aiboxd/internal/adapters/inbound/cli/options"
)

// This file is the ROOT's own support: the sorted command names, the usage
// refusal, and the shared exit-code names. Everything a VERB also needs lives
// in internal/adapters/inbound/cli/options, because a verb may not import this package.

// usageError is options.UsageError under the root's name.
func usageError(stderr io.Writer, what, why string) int {
	return options.UsageError(stderr, what, why)
}

// exitFor is options.ExitFor under the root's name.
func exitFor(stderr io.Writer, err error) int { return options.ExitFor(stderr, err) }

// usageErr is options.UsageErr under the root's name.
func usageErr(err error) error { return options.UsageErr(err) }

// newFlagSet is options' empty parse target under the root's name.
func newFlagSet() *flag.FlagSet { return options.NewFlagSet() }

// splitRootArgs and dropConfigFlag are options' argv rules under the root's names.
func splitRootArgs(args []string) (rootArgs, rest []string) { return options.SplitRootArgs(args) }

func dropConfigFlag(args []string) []string { return options.DropConfigFlag(args) }

func optionsManualPage(sections ...section) string { return options.ManualPage(sections...) }

func optionsExitStatusLines() []string { return options.ExitStatusLines() }

// sortedCommandNames is the dispatch table's keys in a stable order.
func sortedCommandNames() []string {
	names := make([]string, 0, len(commands))
	for name := range commands {
		names = append(names, name)
	}
	// Insertion sort: three entries, and the alternative is an import for it.
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
	return names
}

// rootFlagSet is the ROOT's own flag set, re-exported so the root's tests can
// assert the page it renders.
func rootFlagSet() *flag.FlagSet { return options.RootFlagSet() }
