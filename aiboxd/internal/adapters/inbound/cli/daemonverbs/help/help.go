package help

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/client"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/flags"
	"aiboxd/internal/adapters/inbound/cli/options"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/ui"
)

// This file renders the pages of the daemon verbs: `create`, `list`, `get`,
// `exec`, `stop`, `stdin`, `logs` and the `fs` verbs (`fs write`, `fs read`,
// `fs mkdir`).
//
// They are the CLIENTS of a running daemon, which is what separates them from the
// `sandbox` group in the one fact an operator can be wrong about: where the sandbox
// lives. The DESCRIPTION of every page states it, because the two sets of verb
// names are otherwise identical and the group's `list` on a host with three
// daemon-created sandboxes answers with an empty table.
//
// The flags are rendered from flags.FlagSet, which is the daemon's registration
// plus the verb's own, so a page cannot document a flag its parser rejects. They go
// in an OPTIONS block rather than RUN OPTIONS because these are not the daemon's
// own start settings: `create -image` is the image to LAUNCH, not the demo image.

// VerbUsage is `<verb> -h`: the verb's own page.
//
// `exec` passes its own EXIT STATUS block: the command's status is passed through
// unchanged, so the family's "1 the command failed" beside it would quote a rule
// the verb does not follow (see ExecExitStatus).
//
// THE KEY IS THE VERB, THE PATH IS THE PATH PREFIX. An `fs` verb is keyed
// "fs write" — one key for the doc entry and the flag set, so the group and the
// verb cannot disagree — and the page divides it: SYNOPSIS and NAME read `aiboxd
// fs write`, and the doc and the flags stay keyed by the whole verb.
// Summary is one verb's one-line description, the string the root page's COMMANDS
// block carries. It is the doc entry's DESCRIPTION text cut at its first sentence,
// so a verb listed on the root page and a verb with a page cannot disagree.
func Summary(verb string) string {
	d := daemonVerbDocFor(verb)
	line := d.description
	if i := strings.Index(line, ". "); i > 0 {
		line = line[:i+1]
	}
	return line
}

// Usage is one daemon verb's own page, so the root's table can render it without
// reaching into the help file's private name.
func Usage(verb string) string { return VerbUsage(verb) }

// VerbUsage renders one verb's page.
func VerbUsage(verb string) string {
	pathPrefix, cmd := "aiboxd ", verb
	if rest, ok := strings.CutPrefix(verb, "fs "); ok {
		pathPrefix, cmd = "aiboxd fs ", rest
	} else if rest, ok := strings.CutPrefix(verb, "sandbox "); ok {
		pathPrefix, cmd = "aiboxd sandbox ", rest
	}
	d := daemonVerbDocFor(verb)
	exitStatus := ui.ExitStatusLines()
	if len(d.exitStatus) > 0 {
		exitStatus = d.exitStatus
	}
	return ui.CommandPageWithExitStatus("aiboxd", pathPrefix, cmd, d.description,
		flags.PageFlagSet(verb), nil, "OPTIONS", []options.Section{daemonAddressSection()},
		nil, exitStatus, d.examples, []string{"  aiboxd(8)", "  aiboxd-sandbox(8)"},
		d.operand)
}

// daemonVerbDoc is one verb's page data: what the renderer cannot know.
type daemonVerbDoc struct {
	description string
	operand     string
	examples    []string
	exitStatus  []string
}

// daemonAddressSection is the prose block every daemon verb carries: where the
// address and the credential come from.
//
// It is one options.Section rather than a sentence per OPTIONS line because a phrase cannot
// state five sources and their order, and the order is the whole answer to "why is
// it talking to the wrong port".
func daemonAddressSection() options.Section {
	return options.Section{Header: "CONNECTION", Lines: ui.WrapParagraph(
		"The daemon is addressed with -" + options.HTTPFlagName() + ", then " + options.HTTPEnvName() + ", then the " +
			"config file's " + options.HTTPFlagName() + " key, and with none of them " + client.DefaultAddr +
			", the address the example config and the unit use — so a plain `aiboxd " +
			"list` reaches a daemon started there. The credential is -" + options.AuthTokenFlagName() +
			", then " + options.AuthTokenEnvName() + ", then the config file, and with none of them the " +
			"token file (default " + options.DefaultTokenPath() + ", set by -" + options.TokenFileFlagName() +
			") that `aiboxd run` generates. This drives " +
			"a RUNNING daemon; `aiboxd sandbox-dev` creates sandboxes in this process only.")}
}

// ExecExitStatus is `exec`'s EXIT STATUS block: the command's own status, passed
// through, plus the one number this side reserves, plus what -detach changes.
//
// It REPLACES the family's three lines rather than extending them, because a page
// printing "1 the command failed" beside a pass-through 0-255 would quote a rule
// the verb does not follow.
//
// The -detach row is separate because it is a different MEANING of exit 0: with
// -detach the verb returns as soon as the command starts, so 0 says "started",
// not "succeeded" — the command's own status is never awaited (See execDetached).
var ExecExitStatus = []string{
	"  0-255  the command's own exit status, passed through unchanged",
	"  1      aiboxd failed before the command could run; the reason is on stderr",
	"  0      with -detach, the command started; its status is not awaited",
}

// DocFor is daemonVerbDoc for one verb.
var DocFor = map[string]daemonVerbDoc{
	"create": {
		description: "Create one sandbox on the running daemon and print its id. -image and -source-snapshot are alternative sources: give one, not both.",
		examples: []string{
			"  aiboxd create -image alpine:3.20",
			"  aiboxd create -image alpine:3.20 -env FOO=bar -env BAZ=qux",
			"  aiboxd create -source-snapshot snap_7",
			"  aiboxd create -http 127.0.0.1:8081",
		},
	},
	"list": {
		description: "List the sandboxes the running daemon holds.",
		examples: []string{
			"  aiboxd list",
			"  aiboxd list -q",
			"  aiboxd list -json",
		},
	},
	"get": {
		description: "Show one sandbox the running daemon holds.",
		operand:     "NAME",
		examples: []string{
			"  aiboxd get sb-1",
			"  aiboxd get sb-1 -json",
		},
	},
	"exec": {
		description: "Run a command in a sandbox's current session, streaming its output. A stopped sandbox is resumed once, automatically.",
		operand:     "NAME -- CMD [ARG...]",
		exitStatus:  ExecExitStatus,
		examples: []string{
			"  aiboxd exec sb-1 -- /bin/sh -c 'uname -a'",
			"  aiboxd exec sb-1 -- env",
			"  aiboxd exec -detach sb-1 -- /bin/sh -c 'sleep 60'",
			"  aiboxd exec -detach -stdin sb-1 -- cat",
		},
	},
	"stop": {
		description: "Stop a sandbox's current session on the running daemon.",
		operand:     "NAME",
		examples: []string{
			"  aiboxd stop sb-1",
			"  aiboxd stop sb-1 -json",
		},
	},
	"start": {
		description: "Resume a stopped sandbox and print its new session id. A sandbox that is already running is not an error.",
		operand:     "NAME",
		examples: []string{
			"  aiboxd start sb-1",
			"  aiboxd start sb-1 -json",
		},
	},
	"delete": {
		description: "Delete a sandbox record from the running daemon. A running sandbox is refused unless -force is passed; -force stops it as part of the delete.",
		operand:     "NAME",
		examples: []string{
			"  aiboxd delete sb-1",
			"  aiboxd delete -force sb-1",
			"  aiboxd delete -orphan-snapshots sb-1",
		},
	},
	"stdin": {
		description: "Stream local stdin into a running command on the daemon.",
		operand:     "NAME CMDID",
		examples: []string{
			"  printf 'hello\\n' | aiboxd stdin sb-1 cmd_1",
			"  aiboxd stdin -no-close sb-1 cmd_1 < part1.bin",
			"  printf 'more\\n' | aiboxd stdin sb-1 cmd_1 -json",
		},
	},
	"logs": {
		description: "Print a command's recorded logs from the running daemon.",
		operand:     "NAME CMDID",
		examples: []string{
			"  aiboxd logs sb-1 cmd_1",
			"  aiboxd logs sb-1 cmd_1 -json",
		},
	},
	"fs write": {
		description: "Upload a local file into a sandbox on the running daemon.",
		operand:     "NAME PATH",
		examples: []string{
			"  aiboxd fs write sb-1 /vercel/sandbox/hello.txt -source hello.txt",
			"  aiboxd fs write sb-1 notes/hello.txt -cwd /vercel/sandbox -source hello.txt",
			"  aiboxd fs write sb-1 bin/run.sh -cwd /vercel/sandbox -source run.sh -mode 0755",
		},
	},
	"fs read": {
		description: "Write a sandbox file's raw bytes to stdout.",
		operand:     "NAME PATH",
		examples: []string{
			"  aiboxd fs read sb-1 /vercel/sandbox/notes/hello.txt",
			"  aiboxd fs read sb-1 notes/hello.txt -cwd /vercel/sandbox",
		},
	},
	"fs mkdir": {
		description: "Create a directory in a sandbox on the running daemon.",
		operand:     "NAME PATH",
		examples: []string{
			"  aiboxd fs mkdir sb-1 /vercel/sandbox/notes",
			"  aiboxd fs mkdir sb-1 notes -cwd /vercel/sandbox",
		},
	},
	"sandbox create": {
		description: "Create one sandbox on the running daemon and print its id. -image and -source-snapshot are alternative sources: give one, not both.",
		examples: []string{
			"  aiboxd sandbox create -image alpine:3.20",
			"  aiboxd sandbox create -image alpine:3.20 -env FOO=bar -env BAZ=qux",
			"  aiboxd sandbox create -source-snapshot snap_7",
		},
	},
	"sandbox ls": {
		description: "List the sandboxes the running daemon holds.",
		examples: []string{
			"  aiboxd sandbox ls",
			"  aiboxd sandbox ls -q",
			"  aiboxd sandbox ls -json",
		},
	},
	"sandbox inspect": {
		description: "Show one sandbox the running daemon holds.",
		operand:     "NAME",
		examples: []string{
			"  aiboxd sandbox inspect sb-1",
			"  aiboxd sandbox inspect sb-1 -json",
		},
	},
	"sandbox exec": {
		description: "Run a command in a sandbox's current session, streaming its output. A stopped sandbox is resumed once, automatically.",
		operand:     "NAME -- CMD [ARG...]",
		exitStatus:  ExecExitStatus,
		examples: []string{
			"  aiboxd sandbox exec sb-1 -- /bin/sh -c 'uname -a'",
			"  aiboxd sandbox exec -detach sb-1 -- /bin/sh -c 'sleep 60'",
		},
	},
	"sandbox logs": {
		description: "Print a command's recorded logs from the running daemon.",
		operand:     "NAME CMDID",
		examples: []string{
			"  aiboxd sandbox logs sb-1 cmd_1",
			"  aiboxd sandbox logs sb-1 cmd_1 -json",
		},
	},
	"sandbox start": {
		description: "Resume a stopped sandbox and print its new session id. A sandbox that is already running is not an error.",
		operand:     "NAME",
		examples: []string{
			"  aiboxd sandbox start sb-1",
			"  aiboxd sandbox start sb-1 -json",
		},
	},
	"sandbox stop": {
		description: "Stop a sandbox's current session on the running daemon.",
		operand:     "NAME",
		examples: []string{
			"  aiboxd sandbox stop sb-1",
			"  aiboxd sandbox stop sb-1 -json",
		},
	},
	"sandbox delete": {
		description: "Delete a sandbox record from the running daemon. A running sandbox is refused unless -force is passed; -force stops it as part of the delete.",
		operand:     "NAME",
		examples: []string{
			"  aiboxd sandbox delete sb-1",
			"  aiboxd sandbox delete -force sb-1",
			"  aiboxd sandbox delete -orphan-snapshots sb-1",
		},
	},
	"sandbox stdin": {
		description: "Stream local stdin into a running command on the daemon.",
		operand:     "NAME CMDID",
		examples: []string{
			"  printf 'hello\\n' | aiboxd sandbox stdin sb-1 cmd_1",
			"  aiboxd sandbox stdin -no-close sb-1 cmd_1 < part1.bin",
		},
	},
	"sandbox help": {
		description: "Print the sandbox group page, or one verb's page.",
		operand:     "[VERB]",
		examples: []string{
			"  aiboxd sandbox help",
			"  aiboxd sandbox help ls",
		},
	},
}

// daemonVerbDocFor is DocFor with a total answer: every verb in the
// dispatch table has an entry, and a test checks the two against each other, so the
// fallback is unreachable by a verb that is actually dispatched.
func daemonVerbDocFor(verb string) daemonVerbDoc {
	if d, ok := DocFor[verb]; ok {
		return d
	}
	return DocFor["get"]
}

// Names is the top-level daemon verbs in listing order: the ones the
// dispatch table spells as bare `aiboxd <verb>`. Test seam: only the
// daemonverbs tests read Names; the SET is the dispatch table's, so a verb
// cannot be listed here without being reachable. The `fs` group is a command of
// its own with its own page, so its verbs are not spellings of `aiboxd <verb>`
// and do not belong here.
var Names = []string{"create", "list", "get", "exec", "stop", "start", "delete", "stdin", "logs"}
