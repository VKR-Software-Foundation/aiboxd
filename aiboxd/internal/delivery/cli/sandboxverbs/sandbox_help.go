package sandboxverbs

import (
	"aiboxd/internal/delivery/cli/options"
	"flag"

	"aiboxd/internal/delivery/cli/ui"
)

// This file renders `aiboxd sandbox`'s pages. The per-verb pages go through
// cliui, as every other command's do; the GROUP page is a manual page with a
// COMMANDS block instead of an OPTIONS block, because a group takes verbs where
// a command takes work.
//
// The group's options.Section order:
//
//	NAME / SYNOPSIS / DESCRIPTION / COMMANDS / GLOBAL OPTIONS / EXIT STATUS /
//	EXAMPLES / SEE ALSO
//
// NOTHING HERE DECIDES A FLAG. -backend, -config, -dns, -gid-policy and the
// -assets-dir root are documented because sandboxGroupFlagSet REGISTERS them;
// each verb's page documents exactly what sandboxVerbFlagSet registers for that
// verb. A page cannot document a flag its parser would reject.
//
// Backend note: the group serves -backend=fake. -backend=real is refused for
// create and exec BEFORE a backend is wired, because the VMM outlives this
// process and no later invocation could stop it; those verbs are the daemon's.
// The -backend flag stays registered (create and exec must parse it to refuse it,
// and the rest accept it harmlessly), so the page documents it as every other
// group flag.
//
// NO FLAG ON THIS GROUP IS MARKED REQUIRED, and that is a fact rather than an
// omission: no verb binds a socket, so no credential is consumed, and the real
// backend is refused rather than preflighted. The root and `run` pages keep the
// marker, because there the API's token and the real backend's paths are what a
// start cannot proceed without.

// sandboxGroupSections is the group page's whole body, in order.
func sandboxGroupSections(group *flag.FlagSet) []options.Section {
	labels, descs := sandboxVerbColumns()
	return []options.Section{
		{Header: "NAME", Lines: []string{
			"  aiboxd sandbox - drive sandboxes in process, through the application layer",
		}},
		{Header: "SYNOPSIS", Lines: []string{
			"  aiboxd sandbox [GLOBAL OPTIONS] VERB [ARGS]",
		}},
		{Header: "DESCRIPTION", Lines: cliui.WrapParagraph(
			"Create, inspect, exec into and stop sandboxes through the application layer, " +
				"with no daemon and no socket. The sandbox a verb creates lives in this " +
				"process only: a later invocation starts with an empty list, so nothing a " +
				"verb creates outlives the process that created it. " +
				"-backend=fake is the only backend the group serves. -backend=real is " +
				"refused for create and exec: a real VMM outlives the process that booted " +
				"it, and no later `aiboxd sandbox` invocation could stop it. To run real " +
				"sandboxes, start the daemon and use the daemon verbs: `aiboxd create`, " +
				"`aiboxd list`, `aiboxd get`, `aiboxd exec`, `aiboxd stop`, " +
				"`aiboxd start`, `aiboxd stdin`, `aiboxd logs` and `aiboxd fs`.")},
		{Header: "COMMANDS", Lines: cliui.Columns(labels, descs)},
		cliui.OptionsSection("GLOBAL OPTIONS", cliui.OptionEntries(group, nil)),
		{Header: "EXIT STATUS", Lines: cliui.ExitStatusLines()},
		{Header: "EXAMPLES", Lines: []string{
			"  aiboxd sandbox create -image alpine:3.20 -dns 192.0.2.53",
			"  aiboxd sandbox list -json",
			"  aiboxd sandbox help",
		}},
		{Header: "SEE ALSO", Lines: []string{
			"  aiboxd(8), aiboxd-sandbox-create(8), aiboxd-sandbox-exec(8)",
		}},
	}
}

// sandboxVerbColumns is the COMMANDS block's two columns, in listing order.
func sandboxVerbColumns() (labels, descs []string) {
	for _, name := range sandboxVerbNames() {
		labels = append(labels, name)
		descs = append(descs, sandboxVerbs[name].summary)
	}
	return labels, descs
}

// sandboxGroupUsage is `aiboxd sandbox help`: the group's own page.
func GroupUsage() string {
	fs, _ := sandboxGroupFlagSet()
	return cliui.ManualPage(sandboxGroupSections(fs)...)
}

// sandboxVerbUsage is `<verb> -h`: the verb's own page, rendered by cliui.
//
// optionsHeader is OPTIONS rather than RUN OPTIONS because these are verbs of a
// group rather than the daemon, and requiredOf is nil because no verb of this
// group binds a socket or preflights an asset: nothing on the page is required
// (see the file comment).
func sandboxVerbUsage(verb string) string {
	v := sandboxVerbs[verb]
	exitStatus := v.exitStatus
	if len(exitStatus) == 0 {
		exitStatus = cliui.ExitStatusLines()
	}
	return cliui.CommandPageWithExitStatus("aiboxd", "aiboxd sandbox ", verb, v.description,
		sandboxVerbFlagSet(verb), nil, "OPTIONS", nil,
		nil, exitStatus, v.examples, []string{"  aiboxd-sandbox(8)"}, v.operand)
}

// GroupSummary is the group's one-line summary as the root page lists it.
func GroupSummary() string { return sandboxSummary }

// sandboxSummary is the group's DESCRIPTION, and the summary the root page lists.
// It carries the real-backend warning because the root page is where a reader
// decides whether this command is the one they want.
const sandboxSummary = "Create, inspect, exec into and stop sandboxes through the " +
	"application layer, with no daemon and no socket (-backend=fake only; " +
	"-backend=real belongs to the daemon verbs)."

// sandboxExecExitStatus is the EXIT STATUS block for `exec` alone.
//
// The guest's status is PASSED THROUGH unchanged, because an exec is for putting
// a guest command's code into a pipeline. That means the guest may exit 1, and
// this process may also exit 1 because the exec never ran. There is no spare
// number to give the CLI side: 0-255 is the guest's whole range, and remapping
// the guest's code would make `sandbox exec ... -- sh -c 'exit 7'` report a
// status that is not the guest's.
//
// The distinction is in the OUTPUT, not in the number, and the table says so on
// the row that would otherwise collide: a CLI-side failure prints FAILED: on
// stderr and leaves the guest's streams empty; a guest that exited 1 printed the
// command's own output.
var sandboxExecExitStatus = []string{
	"  0-255  the guest command's own exit code, passed through unchanged",
	"  1      also a CLI-side failure (the exec never ran); the FAILED: line on stderr is what tells the two apart",
	"  2      the command line was wrong: no sandbox name, or no -- before the command",
}
