package sandboxverbs

import (
	"flag"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/flags"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/help"
)

// This file re-exports the small surface tests and external callers use, so the
// root stays the one import path for the sandbox group's pages and flag set.
// The implementations live in the subpackages that own them.

// GroupUsage is `aiboxd sandbox-dev help`: the group's own page.
func GroupUsage() string { return help.GroupUsage() }

// GroupSummary is the group's one-line summary as the root page lists it.
func GroupSummary() string { return help.GroupSummary() }

// Summary is the group's one-line summary.
func Summary() string { return help.Summary() }

// VerbUsage is `<verb> -h`: the verb's own page, rendered by ui.
func VerbUsage(verb string) string { return help.VerbUsage(verb) }

// GroupFlagSet is the page's and argv splitter's view of the group's own flags.
func GroupFlagSet() (*flag.FlagSet, *options.Options) { return flags.GroupFlagSet() }

// JSONFlag is the machine-readable switch on list, get, create and stop.
const JSONFlag = flags.JSONFlag
