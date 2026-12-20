package options

import (
	"flag"

	cliui "aiboxd/internal/delivery/cli/ui"
)

// This file is the TOP-LEVEL manual page and the flag sets it is rendered from.
// It lives in options because the root dispatcher and the help command both
// render it, and neither may import the other.

// RootFlagSet is the ROOT's own flag set: -config and nothing else. It is the
// set SplitRootArgs consumes, and the one the root page's OPTIONS describes.
func RootFlagSet() *flag.FlagSet {
	fs := NewFlagSet()
	fs.String(configFlag, "", "TOML settings file; precedes the command")
	return fs
}

// RunFlagSet is `run`'s own flag set, as the binary builds it. It is the ONE
// place `run`'s page takes its settings from.
func RunFlagSet() *flag.FlagSet {
	fs := NewFlagSet()
	RegisterFlags(fs)
	return fs
}

// UsageText is the top-level manual page, rendered from the command table and
// the flag sets the binary actually parses, so none of them can drift from it.
func UsageText() string {
	return RootHelp()
}

// rootSummary is the root page's DESCRIPTION.
const rootSummary = "Firecracker/Kata sandbox daemon serving the Vercel Sandbox API."

// RootSummary is the root page's DESCRIPTION, exported so the root package's own
// page and this one cannot say two different things about the binary.
const RootSummary = rootSummary

// rootExamples orders the examples by what a NEW operator can run: the fake
// backend first, because -backend=real refuses to start without -chroot-base
// and -cache-dir and a fresh host has neither.
func rootExamples() []string {
	return []string{
		"  aiboxd run -backend=fake",
		"  aiboxd -config /etc/aiboxd/config.toml run",
		"  aiboxd status",
		"  aiboxd status --quiet",
		"  aiboxd run -backend=real -chroot-base=/var/lib/aiboxd -cache-dir=/var/cache/aiboxd",
	}
}

// RootHelp is the binary's own manual page, given the command table's summaries.
func RootHelp() string {
	return RenderRootHelp(RootFlagSet(), RunFlagSet(), nil)
}

// RootHelpWithTable is RootHelp with the dispatch table's command names and
// one-line summaries, which only the root package can name.
func RootHelpWithTable(table func() (names, descs []string)) string {
	return RenderRootHelp(RootFlagSet(), RunFlagSet(), table)
}

// renderRootHelp renders the root page. cmdNames/cmdDescs are the dispatch
// table's, passed in because the table (and therefore "which verbs exist") is
// the root's, and a page must not name a command the binary does not dispatch.
func RenderRootHelp(root, runSet *flag.FlagSet, table func() (names, descs []string)) string {
	var cmdLabels, cmdDescs []string
	if table != nil {
		cmdLabels, cmdDescs = table()
	}
	cmdLabels = append(cmdLabels, "help")
	cmdDescs = append(cmdDescs, "print this page, or one command's page")

	return ManualPage(
		Section{Header: "NAME", Lines: []string{"  aiboxd - Firecracker/Kata sandbox daemon for the Vercel Sandbox API"}},
		Section{Header: "SYNOPSIS", Lines: []string{"  aiboxd [GLOBAL OPTIONS] COMMAND [OPTIONS]"}},
		Section{Header: "DESCRIPTION", Lines: cliui.WrapParagraph(rootSummary)},
		Section{Header: "COMMANDS", Lines: cliui.Columns(cmdLabels, cmdDescs)},
		cliui.OptionsSection("GLOBAL OPTIONS", cliui.OptionEntries(root, nil)),
		cliui.OptionsSection("RUN OPTIONS", cliui.OptionEntries(runSet, RequiredFlagNames)),
		Section{Header: "EXIT STATUS", Lines: ExitStatusLines()},
		Section{Header: "EXAMPLES", Lines: rootExamples()},
		Section{Header: "SEE ALSO", Lines: []string{"  aiboxd(8), ip-netns(8), systemd.service(5)"}},
	)
}

// RunUsage is `run -h`: the command's own page, with `run`'s flags and no other.
func RunUsage() string {
	return CommandPage("run",
		"Run the daemon in the foreground; it does not fork or detach.",
		RunFlagSet(), nil, []Section{RealBackendSection(), DNSSection()})
}

// HelpUsage is `help -h`: how to ask for help, and nothing else.
func HelpUsage() string {
	return ManualPage(
		Section{Header: "USAGE", Lines: []string{"  aiboxd help [COMMAND]"}},
		Section{Header: "DESCRIPTION", Lines: cliui.WrapParagraph(
			"Print the top-level manual page, or COMMAND's own page.")},
		Section{Header: "EXAMPLES", Lines: []string{
			"  aiboxd help",
			"  aiboxd help run",
		}},
		Section{Header: "SEE ALSO", Lines: []string{"  aiboxd(8)"}},
	)
}

// RootUsageLine is the root page's USAGE line, kept exported for the dispatcher.
const RootUsageLine = "  aiboxd [OPTIONS] COMMAND [ARGS]"
