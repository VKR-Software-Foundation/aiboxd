package cli

import (
	"flag"

	"aiboxd/internal/adapters/inbound/cli/options"
	cliui "aiboxd/internal/adapters/inbound/cli/ui"
)

// RenderRootHelp is the binary's own manual page, with the dispatch table's
// command list.
func RenderRootHelp(root, runSet *flag.FlagSet) string {
	return options.RenderRootHelp(root, runSet, commandNames)
}

// HelpWrapColumn is cliui's wrap column, under the name the man-page tests use.
// The VALUE is the shared renderer's, not a second constant: two copies of the
// number are two ways for a page to be wrapped at a different width.
const HelpWrapColumn = cliui.WrapColumn
