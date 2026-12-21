package fs

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/options"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/ui"
)

// This file is `aiboxd fs`: a command GROUP of the three filesystem verbs a
// RUNNING daemon answers, `write`, `read` and `mkdir`.
//
// It is a client of the daemon for the same reason the five top-level verbs are
// (daemonverbs/doc.go:1-8): the files live in a guest the daemon owns, so a
// process-local adapter could not see them. The routes are the SDK's
// (`/fs/write`, `/fs/read`, `/fs/mkdir`) and require a session id, which is why
// every verb resolves NAME to its CURRENT session first.
//
// # Guest paths have slash semantics
//
// PATH is a GUEST path, so it is cleaned with path.Clean and never with
// filepath: the client runs on a Linux host today, but a command whose meaning
// changes with the host's separator is one that writes a different file than the
// one named. A guest path is either absolute (a leading slash) or relative to
// -cwd; there is no other base, because neither route on this wire accepts one.
//
// # The -cwd rules, stated once
//
//	-cwd supplied  it must be ABSOLUTE. A relative base is resolved by the
//	               daemon against a working directory the client cannot see, so
//	               accepting one would make the request's meaning depend on
//	               state this side does not hold.
//	PATH absolute  needs no -cwd. With -cwd, PATH must be INSIDE it: the write
//	               route needs a base and an archive entry relative to that
//	               base, and a PATH outside it is not expressible as one entry.
//	PATH relative  REQUIRES an absolute -cwd, and must not escape it. The routes
//	               refuse a relative path with an empty base (handlers/fs.go:70
//	               "x-cwd header is required", handlers/fs_read_mkdir.go:266-270
//	               "cwd is required for a relative path"), and there is no
//	               session-cwd fallback to rely on.
//
// Every refusal is made HERE, as a usage error, rather than sent to the daemon to
// be refused there: a path that leaves the base, or one the route cannot even
// address, is the command line's mistake, and a 400 from the daemon would name a
// route rather than the argument.

// fsVerb is one entry in the group's command table.
type fsVerb struct {
	// summary is the one-line description in the group page's COMMANDS block.
	summary string
	// operand is the SYNOPSIS operand the verb's own page names.
	operand string
}

// fsVerbs is the group's dispatch table. It is DATA for the reason sandboxVerbs
// is: the group page is rendered FROM it, so a verb listed but not dispatched,
// and one dispatched but not listed, is a disagreement with one source.
var fsVerbs = map[string]fsVerb{
	"write": {
		summary: "upload a local file into the sandbox",
		operand: "NAME PATH",
	},
	"read": {
		summary: "copy a sandbox file to stdout",
		operand: "NAME PATH",
	},
	"mkdir": {
		summary: "create a directory, and missing parents",
		operand: "NAME PATH",
	},
}

// fsVerbOrder is the group page's listing order: upload, then read back, then
// the one verb that creates something with no content.
var fsVerbOrder = []string{"write", "read", "mkdir"}

// fsVerbNames is the table's keys in listing order, with anything added to the
// map but not to fsVerbOrder listed after it rather than dropped.
func fsVerbNames() []string {
	names := make([]string, 0, len(fsVerbs))
	for _, name := range fsVerbOrder {
		if _, ok := fsVerbs[name]; ok {
			names = append(names, name)
		}
	}
	for name := range fsVerbs {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// fsWriteLimit is the largest source `fs write` will send in one upload.
//
// It is a CLIENT limit matching the routes' own: the daemon reads the whole
// archive before writing anything (handlers/fs.go:76) and caps one entry at 64
// MiB. Refusing on this side means a 100 MiB file fails as "the file is too big"
// before it is read into memory, rather than after.
const fsWriteLimit = 64 << 20

// fsCommonFlagNames is what `fs write`, `fs read` and `fs mkdir` each bind
// beyond the daemon's own flags, so the PATH splitter recognises their values.
func fsCommonFlagNames() []string {
	return []string{"source", "cwd", "mode", options.JSONFlagName}
}

// fsSplitFlagSet is the flag set splitFsArgs walks: the daemon's registration
// plus every fs verb's own flags, so a flag written on either side of the verb
// is known to be a flag — and whether it takes a value.
//
// The fs verbs bind -source/-cwd/-mode through registerDaemonVerbs, which SKIPS
// the daemon's names for them (daemonVerbShadow). The group page's set is
// therefore one verb's set at a time; the splitter needs the UNION, because it
// runs before it knows which verb it is looking at.
func fsSplitFlagSet() *flag.FlagSet {
	fs := options.NewFlagSet()
	options.RegisterFlagsExcept(fs, fsCommonFlagNames())
	fs.String("source", "-", "local file to upload, or - for stdin")
	fs.String("cwd", "", "absolute base directory inside the sandbox")
	fs.String("mode", "0644", "file mode in octal, for example 0755")
	fs.Bool(options.JSONFlagName, false, "print the daemon's JSON response")
	return fs
}

// fsGroupPageFlagSet is the group page's GLOBAL OPTIONS: only the connection
// flags the group reads before its verb.
//
// The page documents what the GROUP accepts before its verb. -source and -mode
// mean nothing to `fs read`, so they belong on `fs write`'s page and not here;
// -cwd does apply to all three, but it is still the verb's setting and is
// documented there, once per verb, so a reader of `fs mkdir -h` sees it. Daemon
// start settings are accepted by the shared parser but are not group-level
// flags, so they stay off the page.
func fsGroupPageFlagSet() *flag.FlagSet {
	fs := options.NewFlagSet()
	options.RegisterConnectionFlagsInto(fs)
	return fs
}

// splitFsArgs finds the VERB: the first token that is neither a flag nor a
// flag's value, the rule sandboxverbs/help's SplitArgs states (sandboxverbs/help/help_page.go:60-74) and this
// copies because the two walk different flag sets — a group page here, a group
// page plus every verb's own there.
func splitFsArgs(args []string) (verb string, before, after []string) {
	fs := fsSplitFlagSet()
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
		// A non-boolean flag written without "=" takes the next token, which is
		// why `fs -cwd /tmp write` must not read /tmp as the verb.
		if i+1 < len(args) {
			i++
			before = append(before, args[i])
		}
	}
	return "", args, nil
}

// CmdWithStdin is `aiboxd fs`: dispatch one verb, or print a page, with the
// reader `fs write -source -` consumes.
//
// The group has TWO dispatch sites, like `sandbox`: a bare `fs` or `fs help` is a
// request for a page, and a verb is a request for work. The page path parses the
// flags beside it first (sandboxHelpPage's policy), so `fs -h -backend=nope` is
// refused for the reason a verb would be rather than answered with a page.
func CmdWithStdin(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	verb, before, after := splitFsArgs(args)

	if verb == "" || verb == "help" {
		return fsHelpPage(verb, before, after, stdout, stderr)
	}
	if _, ok := fsVerbs[verb]; !ok {
		fmt.Fprintf(stderr, "aiboxd: no such fs verb %q\n\n", verb)
		fmt.Fprint(stderr, GroupUsage())
		return options.ExitUsage
	}

	// The verb's own parser sees the flags written BEFORE the verb followed by
	// the rest: `fs -cwd /tmp write NAME PATH` and `fs write -cwd /tmp NAME PATH`
	// are the same invocation, and only one of them has the flag after the body
	// of the line. The name is appended so the error messages quote the group.
	argv := append(slices.Clone(before), after...)
	switch verb {
	case "write":
		return fsWriteBody(argv, stdin, stdout, stderr)
	case "read":
		return fsReadBody(argv, stdout, stderr)
	case "mkdir":
		return fsMkdirBody(argv, stdout, stderr)
	}
	// Unreachable: the lookup above lists the verbs, and this switch covers each.
	return options.ExitUsage
}

// fsHelpPage answers a request for a page: the group's page for "" or "help",
// and VERB's page for `help VERB` or `-h VERB`.
//
// A page is answered only after the flags beside it parse, which is the group's
// policy (sandboxverbs/sandbox.go:131-146): a page printed for an argv that does not parse
// teaches that a typo is harmless.
func fsHelpPage(verb string, before, after []string, stdout, stderr io.Writer) int {
	wantVerb := ""
	flags := after
	if verb == "help" {
		if len(flags) > 0 && !strings.HasPrefix(flags[0], "-") {
			wantVerb = flags[0]
			flags = flags[1:]
		}
	}

	args := append(slices.Clone(before), flags...)
	rootArgs, groupArgs := options.SplitRootConfig(args)
	if _, _, _, err := options.ResolveConfigWith(rootArgs, groupArgs, nil, nil,
		func(fs *flag.FlagSet) *options.SandboxVerbFlags {
			vf := &options.SandboxVerbFlags{}
			fs.BoolVar(&vf.Help, "h", false, "print this page")
			fs.BoolVar(&vf.Help, "help", false, "print this page")
			return vf
		}); err != nil {
		return options.ExitFor(stderr, err)
	}

	if wantVerb != "" {
		if _, ok := fsVerbs[wantVerb]; !ok {
			return options.ExitFor(stderr, options.UsageErr(fmt.Errorf("no such fs verb %q", wantVerb)))
		}
		fmt.Fprint(stdout, help.VerbUsage("fs "+wantVerb))
		return options.ExitOK
	}
	fmt.Fprint(stdout, GroupUsage())
	return options.ExitOK
}

// fsGroupSummary is the group's one-line description: the NAME line and the root
// page's COMMANDS row, from ONE string.
const fsGroupSummary = "copy files in and out of a sandbox's current session"

// GroupSummary is the group's one-line description, the string the root page's
// COMMANDS block carries.
func GroupSummary() string { return fsGroupSummary }

// GroupUsage is `aiboxd fs help`: the group's own page.
func GroupUsage() string {
	labels := make([]string, 0, len(fsVerbs))
	descs := make([]string, 0, len(fsVerbs))
	for _, name := range fsVerbNames() {
		labels = append(labels, name)
		descs = append(descs, fsVerbs[name].summary)
	}
	sections := []options.Section{
		{Header: "NAME", Lines: []string{"  aiboxd fs - " + fsGroupSummary}},
		{Header: "SYNOPSIS", Lines: []string{
			"  aiboxd fs [GLOBAL OPTIONS] VERB [ARGS]",
		}},
		{Header: "DESCRIPTION", Lines: ui.WrapParagraph(
			"Upload, download and create files in the session of a sandbox on the running " +
				"daemon. PATH is a guest path with Unix semantics: absolute, or relative to " +
				"-cwd, where a relative PATH requires an absolute -cwd. -cwd is always " +
				"absolute, and a PATH outside it is refused here rather than by the daemon.")},
		{Header: "COMMANDS", Lines: ui.Columns(labels, descs)},
		ui.OptionsSection("GLOBAL OPTIONS", ui.OptionEntries(fsGroupPageFlagSet(), nil)),
		{Header: "EXIT STATUS", Lines: ui.ExitStatusLines()},
		{Header: "EXAMPLES", Lines: []string{
			"  aiboxd fs write sb-1 app/hello.txt -cwd /vercel/sandbox -source hello.txt",
			"  aiboxd fs read sb-1 app/hello.txt -cwd /vercel/sandbox",
			"  aiboxd fs mkdir sb-1 /vercel/sandbox/logs",
		}},
		{Header: "SEE ALSO", Lines: []string{
			"  aiboxd(8), aiboxd-fs-write(8), aiboxd-fs-read(8), aiboxd-fs-mkdir(8)",
		}},
	}
	return options.ManualPage(sections...)
}
