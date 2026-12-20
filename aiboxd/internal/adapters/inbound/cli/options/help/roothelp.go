package help

import (
	"flag"
	"fmt"
	"io"

	"aiboxd/internal/adapters/inbound/cli/options/flags"
	"aiboxd/internal/adapters/inbound/cli/options/model"
	cliui "aiboxd/internal/adapters/inbound/cli/ui"
)

// RootFlagSet is the ROOT's own flag set: -config and nothing else.
func RootFlagSet() *flag.FlagSet {
	fs := flags.NewFlagSet()
	fs.String(model.ConfigFlag, "", "TOML settings file; precedes the command")
	return fs
}

// RunFlagSet is `run`'s own flag set, as the binary builds it.
func RunFlagSet() *flag.FlagSet {
	fs := flags.NewFlagSet()
	flags.RegisterFlags(fs)
	return fs
}

// UsageText is the top-level manual page.
func UsageText() string {
	return RootHelp()
}

const rootSummary = "Firecracker/Kata sandbox daemon serving the Vercel Sandbox API."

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

// RunUsage is `run -h`.
func RunUsage() string {
	return CommandPage("run",
		"Run the daemon in the foreground; it does not fork or detach.",
		RunFlagSet(), nil, []Section{RealBackendSection(), DNSSection()})
}

// HelpUsage is `help -h`.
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
