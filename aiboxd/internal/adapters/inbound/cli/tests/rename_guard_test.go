package tests

import (
	rootcli "aiboxd/internal/adapters/inbound/cli"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/versioncmd"
	"strings"
	"testing"
)

// oldName is what this binary was called before the rename to aiboxd. It must
// not survive in ANY rendered help page: a page that still says `sandboxd` names
// a binary that no longer exists, and the operator's next copy-paste fails with
// "command not found" — which is the failure mode this test exists to stop.
const oldName = "sandboxd"

// TestRenderedHelpNamesAiboxdEverywhere renders every page the binary can print
// and asserts that none of them contains the old name.
//
// It reads the RENDERED text, not the source. A help page is assembled from
// options.Section literals plus a shared renderer that is handed the name, so a
// source-level grep for "sandboxd" can miss a name reintroduced through the
// renderer's argument — which is exactly how NAME and SYNOPSIS are produced.
//
// The set is deliberately every page, not just the root: `run -h`, `version -h`
// and `help -h` are separate renderers, and the rename touched all three.
//
// MUTATION: revert one heading — e.g. the root NAME line back to
// "  sandboxd - ..." — → red, naming the page and the line.
func TestRenderedHelpNamesAiboxdEverywhere(t *testing.T) {
	pages := map[string]string{
		"root":       rootcli.RenderRootHelp(newRootFlagSet(), newRunFlagSet(t)),
		"help -h":    options.HelpUsage(),
		"run -h":     options.RunUsage(),
		"version -h": versioncmd.VersionUsage(),

		// commandPage is the per-command renderer feeding `run -h`; keeping one
		// synthetic call makes a name reintroduced in its prefix argument
		// visible even if runUsage were edited to stop using it.
		"commandPage": options.CommandPage("run", "d", options.RunFlagSet(), nil, nil),
	}

	// The root page is the one an operator sees first; it must exist and must
	// actually be a page, or the loop below would pass on nothing.
	if strings.TrimSpace(pages["root"]) == "" {
		t.Fatal("the root help page rendered empty; this guard would pass on nothing")
	}

	for name, page := range pages {
		if strings.TrimSpace(page) == "" {
			t.Errorf("the %q page rendered empty; the guard cannot vouch for it", name)
			continue
		}
		for i, line := range strings.Split(page, "\n") {
			if strings.Contains(line, oldName) {
				t.Errorf("%s help page, line %d still says %q: %q",
					name, i+1, oldName, strings.TrimSpace(line))
			}
		}
	}
}
