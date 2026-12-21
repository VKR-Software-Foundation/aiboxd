package help

import (
	"flag"
	"fmt"
	"io"

	"aiboxd/internal/adapters/inbound/cli/options/flags"
	"aiboxd/internal/adapters/inbound/cli/options/model"
	"aiboxd/internal/adapters/inbound/cli/ui"
)

// RootFlagSet is the ROOT's own flag set: -config and nothing else.
func RootFlagSet() *flag.FlagSet {
	fs := flags.NewFlagSet()
	fs.String(model.ConfigFlag, "", "TOML settings file; before or after the command")
	return fs
}

// RunFlagSet is `run`'s own flag set, as the binary builds it.
func RunFlagSet() *flag.FlagSet {
	fs := flags.NewFlagSet()
	flags.RegisterFlags(fs)
	return fs
}

var rootHelpTable func() (names, descs []string)

// SetRootHelpTable installs the dispatch table's command names and one-line
// summaries for the top-level manual page.
func SetRootHelpTable(table func() (names, descs []string)) { rootHelpTable = table }

// UsageText is the top-level manual page.
func UsageText() string {
	if rootHelpTable != nil {
		return RootHelpWithTable(rootHelpTable)
	}
	return RootHelp()
}

const rootSummary = "Firecracker/Kata sandbox daemon serving the Vercel Sandbox API."

const rootWarning = "The sandbox-dev group is an in-process fake backend and is not " +
	"the daemon path; use aiboxd sandbox or the top-level daemon verbs for a real daemon."

// RootSummary is the root page's DESCRIPTION.
const RootSummary = rootSummary

func rootExamples() []string {
	return []string{
		"  aiboxd run -backend=fake",
		"  aiboxd -config /etc/aiboxd/config.toml run",
		"  aiboxd status",
		"  aiboxd status --quiet",
		"  aiboxd run -backend=real -chroot-base=/var/lib/aiboxd -cache-dir=/var/cache/aiboxd",
	}
}

// RootHelp is the binary's own manual page.
func RootHelp() string {
	return RenderRootHelp(RootFlagSet(), RunFlagSet(), nil)
}

// RootHelpWithTable is RootHelp with the dispatch table's command names and
// one-line summaries.
func RootHelpWithTable(table func() (names, descs []string)) string {
	return RenderRootHelp(RootFlagSet(), RunFlagSet(), table)
}

// RenderRootHelp renders the root page.
func RenderRootHelp(root, runSet *flag.FlagSet, table func() (names, descs []string)) string {
	var cmdLabels, cmdDescs []string
	if table != nil {
		cmdLabels, cmdDescs = table()
	}
	cmdLabels = append(cmdLabels, "help")
	cmdDescs = append(cmdDescs, "print this page, or one command's page")

	descLines := ui.WrapParagraph(rootSummary)
	descLines = append(descLines, "")
	descLines = append(descLines, ui.WrapParagraph(rootWarning)...)

	return ManualPage(
		Section{Header: "NAME", Lines: []string{"  aiboxd - Firecracker/Kata sandbox daemon for the Vercel Sandbox API"}},
		Section{Header: "SYNOPSIS", Lines: []string{"  aiboxd [GLOBAL OPTIONS] COMMAND [OPTIONS]"}},
		Section{Header: "DESCRIPTION", Lines: descLines},
		Section{Header: "COMMANDS", Lines: ui.Columns(cmdLabels, cmdDescs)},
		ui.OptionsSection("GLOBAL OPTIONS", ui.OptionEntries(root, nil)),
		ui.OptionsSection("RUN OPTIONS", ui.OptionEntries(runSet, RequiredFlagNames)),
		Section{Header: "EXIT STATUS", Lines: ExitStatusLines()},
		Section{Header: "EXAMPLES", Lines: rootExamples()},
		Section{Header: "SEE ALSO", Lines: []string{"  aiboxd(8), ip-netns(8), systemd.service(5)"}},
	)
}

// RunUsage is `run -h`.
func RunUsage() string {
	return ui.CommandPageWithExitStatus("aiboxd", "aiboxd ", "run",
		"Run the daemon in the foreground; it does not fork or detach.",
		RunFlagSet(), RequiredFlagNames, "RUN OPTIONS", nil,
		[]Section{RealBackendSection(), DNSSection()},
		ExitStatusLines(), commandExamples("run"), []string{"  aiboxd(8)"}, "")
}

// HelpUsage is `help -h`.
func HelpUsage() string {
	return ManualPage(
		Section{Header: "USAGE", Lines: []string{"  aiboxd help [COMMAND]"}},
		Section{Header: "DESCRIPTION", Lines: ui.WrapParagraph(
			"Print the top-level manual page, or COMMAND's own page.")},
		Section{Header: "EXAMPLES", Lines: []string{
			"  aiboxd help",
			"  aiboxd help run",
		}},
		Section{Header: "SEE ALSO", Lines: []string{"  aiboxd(8)"}},
	)
}

// RootUsageLine is the root page's USAGE line.
const RootUsageLine = "  aiboxd [OPTIONS] COMMAND [ARGS]"

// UsageError prints the usage refusal and returns the usage exit code.
func UsageError(stderr io.Writer, what, why string) int {
	if what != "" {
		if why != "" {
			fmt.Fprintf(stderr, "aiboxd: %s: %s\n\n", what, why)
		} else {
			fmt.Fprintf(stderr, "aiboxd: no such command %q\n\n", what)
		}
	}
	fmt.Fprint(stderr, UsageText())
	return model.ExitUsage
}
