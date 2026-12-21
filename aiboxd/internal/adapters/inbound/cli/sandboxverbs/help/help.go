package help

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"flag"
	"slices"

	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/flags"
	"aiboxd/internal/adapters/inbound/cli/ui"
)

// This file renders `aiboxd sandbox-dev`'s pages. The per-verb pages go through
// ui, as every other command's do; the GROUP page is a manual page with a
// COMMANDS block instead of an OPTIONS block, because a group takes verbs where
// a command takes work.
//
// The group's options.Section order:
//
//	NAME / SYNOPSIS / DESCRIPTION / COMMANDS / GLOBAL OPTIONS / EXIT STATUS /
//	EXAMPLES / SEE ALSO
//
// NOTHING HERE DECIDES A FLAG. -backend, -config, -dns, -gid-policy and the
// -assets-dir root are documented because flags.GroupFlagSet REGISTERS them;
// each verb's page documents exactly what flags.VerbFlagSet registers for that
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

// verbDoc is one verb's page data: what the renderer cannot know.
type verbDoc struct {
	summary     string
	description string
	operand     string
	examples    []string
	exitStatus  []string
}

// ExecExitStatus is the EXIT STATUS block for `exec` alone.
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
var ExecExitStatus = []string{
	"  0-255  the guest command's own exit code, passed through unchanged",
	"  1      also a CLI-side failure (the exec never ran); the FAILED: line on stderr is what tells the two apart",
	"  2      the command line was wrong: no sandbox name, or no -- before the command",
}

// docs is the group's verb metadata, in one place so the page, the summary and
// the dispatch table's listing order cannot drift apart.
var docs = map[string]verbDoc{
	"create": {
		summary:     "create a sandbox from an image",
		description: "Create one sandbox with -backend=fake, print it, and hold it for this process. -backend=real is refused: start the daemon and use `aiboxd create`.",
		examples: []string{
			"  aiboxd sandbox-dev create -image alpine:3.20 -dns 192.0.2.53",
			"  aiboxd sandbox-dev create -image alpine:3.20 -memory 512 -vcpus 2 -json",
		},
	},
	"list": {
		summary:     "list the sandboxes this process holds",
		description: "List every sandbox held by this process, one row each.",
		examples: []string{
			"  aiboxd sandbox-dev list",
			"  aiboxd sandbox-dev list -q",
			"  aiboxd sandbox-dev list -json",
		},
	},
	"get": {
		summary:     "show one sandbox",
		description: "Show one sandbox by name.",
		operand:     "NAME",
		examples: []string{
			"  aiboxd sandbox-dev get NAME",
			"  aiboxd sandbox-dev get NAME -q",
			"  aiboxd sandbox-dev get NAME -json",
		},
	},
	"exec": {
		summary: "run a command in a sandbox and wait for it",
		// THE DESCRIPTION MUST NOT OVERCLAIM. Output is forwarded per chunk as its
		// channel delivers it, and each stream keeps its own order; the two
		// channels are independent, so chunks that are ready at the same instant
		// are written in whichever order the select picks. "Interleaved" would
		// promise a single ordered stream the port does not have.
		description: "Run one command in a ready sandbox, forwarding its output as it " +
			"arrives (each stream in order), and wait. -backend=real is refused: start " +
			"the daemon and use `aiboxd exec`.",
		operand: "NAME -- CMD [ARG...]",
		examples: []string{
			"  aiboxd sandbox-dev create -dns 192.0.2.53",
			"  aiboxd sandbox-dev exec sb-1 -- /bin/sh -c id",
			"  aiboxd sandbox-dev exec sb-1 -- /bin/ls /",
		},
		exitStatus: ExecExitStatus,
	},
	"stop": {
		summary: "stop a sandbox; stopping twice is not an error",
		description: "Stop one sandbox and release its machine; a second stop is a no-op. " +
			"-backend=real is refused: start the daemon and use `aiboxd stop`.",
		operand: "NAME",
		examples: []string{
			"  aiboxd sandbox-dev stop NAME",
			"  aiboxd sandbox-dev stop NAME -json",
		},
	},
	"help": {
		summary:     "print this page, or one verb's page",
		description: "Print the group's page, or VERB's own page.",
		operand:     "[VERB]",
		examples: []string{
			"  aiboxd sandbox-dev help",
			"  aiboxd sandbox-dev help exec",
		},
	},
}

// VerbOrder is the order the group page lists the verbs in: the lifecycle
// as an operator meets it, then help.
//
// It is the RENDER order only. Dispatch is a map lookup, so a verb added to the
// table is reachable without touching this list; a verb missing from it is
// listed after these, which TestEverySandboxVerbIsDispatchedAndDocumented still
// covers because it reads the table.
var VerbOrder = []string{"create", "list", "get", "exec", "stop", "help"}

// VerbNames lists the docs' keys in render order.
func VerbNames() []string {
	names := make([]string, 0, len(docs))
	for _, name := range VerbOrder {
		if _, ok := docs[name]; ok {
			names = append(names, name)
		}
	}
	for name := range docs {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// VerbSummary is one verb's one-line summary. Test seam: only the sandboxverbs
// tests call it.
func VerbSummary(verb string) string { return docs[verb].summary }

func hasVerb(verb string) bool {
	_, ok := docs[verb]
	return ok
}

// sandboxGroupSections is the group page's whole body, in order.
func sandboxGroupSections(group *flag.FlagSet) []options.Section {
	labels, descs := sandboxVerbColumns()
	return []options.Section{
		{Header: "NAME", Lines: []string{
			"  aiboxd sandbox-dev - drive sandboxes in process, through the application layer",
		}},
		{Header: "SYNOPSIS", Lines: []string{
			"  aiboxd sandbox-dev [GLOBAL OPTIONS] VERB [ARGS]",
		}},
		{Header: "DESCRIPTION", Lines: ui.WrapParagraph(
			"Create, inspect, exec into and stop sandboxes through the application layer, " +
				"with no daemon and no socket ([fake, in-process]). The sandbox a verb creates lives in this " +
				"process only: a later invocation starts with an empty list, so nothing a " +
				"verb creates outlives the process that created it. " +
				"-backend=fake is the only backend the group serves. -backend=real is " +
				"refused for create and exec: a real VMM outlives the process that booted " +
				"it, and no later `aiboxd sandbox-dev` invocation could stop it. To run real " +
				"sandboxes, start the daemon and use the daemon verbs: `aiboxd create`, " +
				"`aiboxd list`, `aiboxd get`, `aiboxd exec`, `aiboxd stop`, " +
				"`aiboxd start`, `aiboxd stdin`, `aiboxd logs` and `aiboxd fs`.")},
		{Header: "COMMANDS", Lines: ui.Columns(labels, descs)},
		ui.OptionsSection("GLOBAL OPTIONS", ui.OptionEntries(group, nil)),
		{Header: "EXIT STATUS", Lines: ui.ExitStatusLines()},
		{Header: "EXAMPLES", Lines: []string{
			"  aiboxd sandbox-dev create -image alpine:3.20 -dns 192.0.2.53",
			"  aiboxd sandbox-dev list -json",
			"  aiboxd sandbox-dev help",
		}},
		{Header: "SEE ALSO", Lines: []string{
			"  aiboxd(8), aiboxd-sandbox-dev-create(8), aiboxd-sandbox-dev-exec(8)",
		}},
	}
}

// sandboxVerbColumns is the COMMANDS block's two columns, in listing order.
func sandboxVerbColumns() (labels, descs []string) {
	for _, name := range VerbNames() {
		labels = append(labels, name)
		descs = append(descs, docs[name].summary)
	}
	return labels, descs
}

// GroupUsage is `aiboxd sandbox-dev help`: the group's own page.
func GroupUsage() string {
	fs, _ := flags.GroupFlagSet()
	return ui.ManualPage(sandboxGroupSections(fs)...)
}

// VerbUsage is `<verb> -h`: the verb's own page, rendered by ui.
//
// optionsHeader is OPTIONS rather than RUN OPTIONS because these are verbs of a
// group rather than the daemon, and requiredOf is nil because no verb of this
// group binds a socket or preflights an asset: nothing on the page is required
// (see the file comment).
func VerbUsage(verb string) string {
	v := docs[verb]
	exitStatus := v.exitStatus
	if len(exitStatus) == 0 {
		exitStatus = ui.ExitStatusLines()
	}
	return ui.CommandPageWithExitStatus("aiboxd", "aiboxd sandbox-dev ", verb, v.description,
		flags.VerbFlagSet(verb), nil, "OPTIONS", nil,
		nil, exitStatus, v.examples, []string{"  aiboxd-sandbox-dev(8)"}, v.operand)
}

// GroupSummary is the group's one-line summary as the root page lists it.
func GroupSummary() string { return Summary() }

// Summary is the group's DESCRIPTION, and the summary the root page lists.
// It carries the real-backend warning because the root page is where a reader
// decides whether this command is the one they want.
const sandboxSummary = "Create, inspect, exec into and stop sandboxes through the " +
	"application layer, with no daemon and no socket (-backend=fake only, " +
	"[fake, in-process]; -backend=real belongs to the daemon verbs)."

// Summary returns the group's one-line summary.
func Summary() string { return sandboxSummary }
