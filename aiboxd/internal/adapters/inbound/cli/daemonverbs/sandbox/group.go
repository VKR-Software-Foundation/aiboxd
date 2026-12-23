package sandbox

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/flags"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/verbs"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/ui"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
)

// This file is `aiboxd sandbox`: a command GROUP of the management verbs that
// drive a RUNNING daemon, `create`, `ls`, `inspect`, `exec`, `logs`, `start`,
// `stop`, `stdin` and `help`.
//
// Each verb is the top-level daemon verb under its group spelling: the body is
// the same, and only the page key and the usage text carry `sandbox `. The
// in-process group is `aiboxd sandbox-dev`, which cannot see a daemon's
// sandboxes; this group is the daemon-backed counterpart.

// sandboxVerb is one entry in the group's command table.
type sandboxVerb struct {
	// summary is the one-line description in the group page's COMMANDS block.
	summary string
}

// sandboxVerbs is the group's dispatch table. It is DATA so the group page is
// rendered FROM it: a verb listed but not dispatched, or dispatched but not
// listed, is a disagreement with one source.
var sandboxVerbs = map[string]sandboxVerb{
	"create":  {summary: "launch one sandbox on the running daemon and print its id"},
	"ls":      {summary: "list the sandboxes the running daemon holds"},
	"inspect": {summary: "show one sandbox's state and current session"},
	"exec":    {summary: "run a command in a sandbox's current session"},
	"logs":    {summary: "print a command's recorded output"},
	"start":   {summary: "resume a stopped sandbox and print its new session id"},
	"stop":    {summary: "stop a sandbox's current session"},
	"delete":  {summary: "delete a sandbox record from the running daemon"},
	"stdin":   {summary: "stream local input into a running command"},
	"help":    {summary: "print this page or a verb's page"},
}

// sandboxVerbOrder is the group page's listing order.
var sandboxVerbOrder = []string{
	"create", "ls", "inspect", "exec", "logs", "start", "stop", "delete", "stdin", "help",
}

// sandboxVerbAliases maps the shorthand spellings to the canonical verb.
var sandboxVerbAliases = map[string]string{
	"list": "ls",
	"ps":   "ls",
	"get":  "inspect",
}

// sandboxVerbNames is the table's keys in listing order, with anything added to
// the map but not to sandboxVerbOrder listed after it rather than dropped.
func sandboxVerbNames() []string {
	names := make([]string, 0, len(sandboxVerbs))
	for _, name := range sandboxVerbOrder {
		if _, ok := sandboxVerbs[name]; ok {
			names = append(names, name)
		}
	}
	for name := range sandboxVerbs {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// sandboxSplitFlagSet is the flag set splitSandboxArgs walks: the daemon's
// registration plus EVERY sandbox verb's own flags, so a flag written before
// the verb is known to be a flag — and whether it takes a value — whichever
// verb follows. The rule mirrors fs's splitter: a non-boolean flag consumes the
// next token, which is why `sandbox -http 127.0.0.1:8081 ls` must not read the
// address as the verb.
func sandboxSplitFlagSet() *flag.FlagSet {
	fs := options.NewFlagSet()
	options.RegisterFlagsExcept(fs, []string{
		"image", "source-snapshot", "project", "env",
		options.JSONFlagName, options.SandboxQuietFlag,
		"detach", "stdin", "no-close", "h", "help",
	})
	fs.String("image", flags.DefaultCreateImage, "image reference to launch")
	fs.String("source-snapshot", "", "snapshot id to create from, instead of -image")
	fs.String("env", "", "environment variable KEY=VALUE, repeatable")
	fs.String("project", "prj_aiboxd", "projectId the create route requires")
	fs.Bool(options.JSONFlagName, false, "print the daemon's JSON response")
	fs.Bool(options.SandboxQuietFlag, false, "print only the id, one per line")
	fs.Bool("detach", false, "start detached and print the command id")
	fs.Bool("stdin", false, "attach stdin to a detached command")
	fs.Bool("no-close", false, "leave the command's stdin open")
	fs.Bool("force", false, "delete a running sandbox, stopping it as part of the delete")
	fs.Bool("orphan-snapshots", false, "delete orphaned snapshots with the sandbox")
	fs.Bool("h", false, "print this command's page")
	fs.Bool("help", false, "print this command's page")
	return fs
}

// splitSandboxArgs finds the VERB: the first token that is neither a flag nor a
// flag's value.
func splitSandboxArgs(args []string) (verb string, before, after []string) {
	fs := sandboxSplitFlagSet()
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if i+1 < len(args) {
				return args[i+1], before, args[i+2:]
			}
			return "", before, nil
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			return a, before, args[i+1:]
		}
		before = append(before, a)
		name, _, hasEq := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if hasEq || options.IsBoolFlag(fs, name) {
			continue
		}
		if i+1 < len(args) {
			i++
			before = append(before, args[i])
		}
	}
	return "", args, nil
}

// CmdWithStdin is `aiboxd sandbox`: dispatch one verb, or print a page, with
// the reader `stdin` consumes.
//
// A bare `sandbox` or `sandbox help` is a request for a page; the page path
// parses the flags beside it first, so `sandbox -h -backend=nope` is refused
// rather than answered with a page.
func CmdWithStdin(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	verb, before, after := splitSandboxArgs(args)

	if verb == "" || verb == "help" {
		return sandboxHelpPage(verb, before, after, stdout, stderr)
	}
	if alias, ok := sandboxVerbAliases[verb]; ok {
		verb = alias
	}
	if _, ok := sandboxVerbs[verb]; !ok {
		fmt.Fprintf(stderr, "aiboxd: no such sandbox verb %q\n\n", verb)
		fmt.Fprint(stderr, GroupUsage())
		return options.ExitUsage
	}

	// The verb's own parser sees the flags written BEFORE the verb followed by
	// the rest: `sandbox -http X ls -q` and `sandbox ls -http X -q` are the same
	// invocation.
	argv := append(slices.Clone(before), after...)
	return dispatchVerb(verb, argv, stdin, stdout, stderr)
}

// dispatchVerb calls the top-level verb's body under the group's page key.
func dispatchVerb(verb string, argv []string, stdin io.Reader, stdout, stderr io.Writer) int {
	key := "sandbox " + verb
	switch verb {
	case "create":
		return verbs.CreateCmdAs(key, argv, stdout, stderr)
	case "ls":
		return verbs.ListCmdAs(key, argv, stdout, stderr)
	case "inspect":
		return verbs.GetCmdAs(key, argv, stdout, stderr)
	case "exec":
		return verbs.ExecCmdAs(key, argv, stdout, stderr)
	case "logs":
		return verbs.LogsCmdAs(key, argv, stdout, stderr)
	case "start":
		return verbs.StartCmdAs(key, argv, stdout, stderr)
	case "stop":
		return verbs.StopCmdAs(key, argv, stdout, stderr)
	case "delete":
		return verbs.DeleteCmdAs(key, argv, stdout, stderr)
	case "stdin":
		return verbs.StdinCmdAs(key, argv, stdin, stdout, stderr)
	}
	// Unreachable: the lookup lists the verbs, and this switch covers each.
	return options.ExitUsage
}

// sandboxHelpPage answers a request for a page: the group's page for "" or
// "help", and VERB's page for `help VERB` or `-h VERB`. A page is answered only
// after the flags beside it parse.
func sandboxHelpPage(verb string, before, after []string, stdout, stderr io.Writer) int {
	wantVerb := ""
	flagsArg := after
	if verb == "help" {
		if len(flagsArg) > 0 && !strings.HasPrefix(flagsArg[0], "-") {
			wantVerb = flagsArg[0]
			flagsArg = flagsArg[1:]
		}
	}

	if wantVerb != "" {
		if alias, ok := sandboxVerbAliases[wantVerb]; ok {
			wantVerb = alias
		}
		if _, ok := sandboxVerbs[wantVerb]; !ok {
			return options.ExitFor(stderr, options.UsageErr(fmt.Errorf("no such sandbox verb %q", wantVerb)))
		}
	}

	args := append(slices.Clone(before), flagsArg...)
	rootArgs, groupArgs := options.SplitRootConfig(args)
	if wantVerb != "" {
		key := "sandbox " + wantVerb
		if _, _, _, err := options.ResolveConfigWith(rootArgs, groupArgs, nil, flags.Shadow(key),
			func(fs *flag.FlagSet) *options.SandboxVerbFlags {
				flags.Register(fs, key, &flags.Flags{})
				return &options.SandboxVerbFlags{}
			}); err != nil {
			return options.ExitFor(stderr, err)
		}
		fmt.Fprint(stdout, help.VerbUsage(key))
		return options.ExitOK
	}
	if _, _, _, err := options.ResolveConfigWith(rootArgs, groupArgs, nil, nil,
		func(fs *flag.FlagSet) *options.SandboxVerbFlags {
			vf := &options.SandboxVerbFlags{}
			fs.BoolVar(&vf.Help, "h", false, "print this page")
			fs.BoolVar(&vf.Help, "help", false, "print this page")
			return vf
		}); err != nil {
		return options.ExitFor(stderr, err)
	}
	fmt.Fprint(stdout, GroupUsage())
	return options.ExitOK
}

// sandboxGroupPageFlagSet is the group page's GLOBAL OPTIONS: only the
// connection flags the group reads before its verb.
func sandboxGroupPageFlagSet() *flag.FlagSet {
	fs := options.NewFlagSet()
	options.RegisterConnectionFlagsInto(fs)
	return fs
}

// sandboxGroupSummary is the group's one-line description: the NAME line and
// the root page's COMMANDS row, from ONE string.
const sandboxGroupSummary = "create, inspect, exec into and stop sandboxes on a running daemon"

// GroupSummary is the group's one-line description.
func GroupSummary() string { return sandboxGroupSummary }

// GroupUsage is `aiboxd sandbox help`: the group's own page.
func GroupUsage() string {
	labels := make([]string, 0, len(sandboxVerbs))
	descs := make([]string, 0, len(sandboxVerbs))
	for _, name := range sandboxVerbNames() {
		labels = append(labels, name)
		descs = append(descs, sandboxVerbs[name].summary)
	}
	sections := []options.Section{
		{Header: "NAME", Lines: []string{"  aiboxd sandbox - " + sandboxGroupSummary}},
		{Header: "SYNOPSIS", Lines: []string{
			"  aiboxd sandbox [GLOBAL OPTIONS] VERB [ARGS]",
		}},
		{Header: "DESCRIPTION", Lines: ui.WrapParagraph(
			"Manage sandboxes on a RUNNING daemon over its HTTP API. The sandbox lives " +
				"in the daemon, so a later invocation sees the same list. This group is the " +
				"daemon-backed counterpart of `aiboxd sandbox-dev`, which creates sandboxes " +
				"in this process only.")},
		{Header: "COMMANDS", Lines: ui.Columns(labels, descs)},
		ui.OptionsSection("GLOBAL OPTIONS", ui.OptionEntries(sandboxGroupPageFlagSet(), nil)),
		{Header: "EXIT STATUS", Lines: ui.ExitStatusLines()},
		{Header: "EXAMPLES", Lines: []string{
			"  aiboxd sandbox create -image alpine:3.20",
			"  aiboxd sandbox ls -q",
			"  aiboxd sandbox exec sb-1 -- uname -a",
		}},
		{Header: "SEE ALSO", Lines: []string{
			"  aiboxd(8), aiboxd-sandbox-dev(8)",
		}},
	}
	return options.ManualPage(sections...)
}
