package cli

import (
	"flag"
	"fmt"
	"io"

	cliui "aiboxd/internal/adapters/inbound/cli/ui"
)

// groupSections is the group page's body, in order.
func groupSections(group *flag.FlagSet) []cliui.Section {
	labels, descs := verbColumns()
	return []cliui.Section{
		{Header: "NAME", Lines: []string{
			"  aiboxd assets - provision the VM assets `aiboxd -backend=real` needs",
		}},
		{Header: "SYNOPSIS", Lines: []string{
			"  aiboxd assets [GLOBAL OPTIONS] VERB [OPTIONS]",
		}},
		{Header: "DESCRIPTION", Lines: cliui.WrapParagraph(
			"Provision the VM assets for `aiboxd -backend=real` from nothing: download the two " +
				"pinned release archives, verify them against their pins, extract the Firecracker " +
				"binaries and the Kata kernel, and carve the erofs rootfs out of partition 1 of the " +
				"Kata disk image. Every verb reads the tree described by the global -dir option; " +
				"verify is offline and writes nothing, status only reports, and clean is the one " +
				"that removes.")},
		{Header: "COMMANDS", Lines: cliui.Columns(labels, descs)},
		cliui.OptionsSection("GLOBAL OPTIONS", cliui.OptionEntries(group, nil)),
		{Header: "EXIT STATUS", Lines: cliui.ExitStatusLines()},
		{Header: "EXAMPLES", Lines: []string{
			"  aiboxd assets fetch",
			"  aiboxd assets -dir /srv/aiboxd/assets status",
			"  aiboxd assets verify",
			"  aiboxd assets clean",
			"  aiboxd assets clean -all",
		}},
		{Header: "SEE ALSO", Lines: []string{"  aiboxd(8), aiboxd.service(5)"}},
	}
}

// verbColumns is the COMMANDS block's two columns, in listing order.
func verbColumns() (labels, descs []string) {
	for _, name := range Names() {
		labels = append(labels, name)
		descs = append(descs, verbs[name].summary)
	}
	return labels, descs
}

// Usage is `aiboxd assets help`: the group's own page.
func Usage() string {
	return cliui.ManualPage(groupSections(groupFlagSet())...)
}

// VerbUsage is `<verb> -h`: the verb's own page, through the shared renderer,
// carrying exactly the flags that verb parses.
func VerbUsage(verbName string) string {
	v := verbs[verbName]
	return cliui.CommandPage(assetsBinary, assetsPathPrefix, verbName, v.description,
		verbFlagSet(verbName), nil, "OPTIONS", nil, nil,
		v.examples, []string{"  aiboxd(8), aiboxd.service(5)"})
}

// Page is the page a name belongs to: the group's for "" and "help", the verb's
// otherwise. Every path that prints a page funnels here, so `assets help`,
// `<verb> -h` and a usage error cannot print two different texts.
func Page(name string) string {
	if name == "" || name == "help" {
		return Usage()
	}
	return VerbUsage(name)
}

// Help is the `help` verb: `assets help [VERB]`.
func Help(_ string, rest []string, stdout, stderr io.Writer) int {
	if len(rest) == 0 {
		fmt.Fprint(stdout, Usage())
		return ExitOK
	}
	want := rest[0]
	if !Known(want) {
		fmt.Fprintf(stderr, "aiboxd: no such assets verb %q\n\n", want)
		fmt.Fprint(stderr, Usage())
		return ExitUsage
	}
	fmt.Fprint(stdout, VerbUsage(want))
	return ExitOK
}
