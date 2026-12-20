package assetscmd

import (
	"flag"
	"fmt"
	"io"
	"strings"

	"aiboxd/internal/cli/ui"
)

// This file is `aiboxd assets`' command surface: the GROUP page, the per-verb
// pages, and the split/parse policy.
//
// WHY THE PAGE IS RENDERED FROM A TABLE. `assets help` used to be a section
// literal with a hand-maintained command list beside a switch statement, so a
// verb could be dispatched and left undocumented. The table is the page's source
// and the dispatch's source, which is the shape `aiboxd sandbox` already uses
// (cmd/aiboxd/sandbox.go) and the shape this group now shares, because the two
// are two groups of the SAME binary.
//
// THE -h POLICY IS SANDBOX'S, verbatim: help wins over the flags written beside
// it, but only after those flags have been parsed and validated. A page printed
// for a command line that does not parse teaches that a typo is harmless.
//
// -dir IS A GROUP FLAG, ACCEPTED ON EITHER SIDE OF THE VERB, exactly as
// `aiboxd sandbox`'s group flags are: `aiboxd assets -dir X fetch` and
// `aiboxd assets fetch -dir X` are the same invocation. That is the rule
// splitAssetsArgs implements (each flag keeps its own operand, so a space-separated
// value is not mistaken for the verb), and the rule sandbox's splitSandboxArgs
// implements; the two are separate implementations because this package must not
// import cmd/aiboxd, so BOTH state the rule here and in sandbox.go and a test on
// either side pins it.

// assetsBinary and assetsPathPrefix are the path words every page carries. The
// prefix ends in a space so NAME and SYNOPSIS build with the same concatenation:
// "aiboxd assets fetch" is the invocation, and a page that said "aiboxd assets
// fetch" in one section and "assetsfetch" in another would be the drift
// TestAssetsPagesNameTheBinaryWithABoxd guards.
const (
	assetsBinary     = "aiboxd"
	assetsPathPrefix = "aiboxd assets "
)

// assetsVerbOrder is the order the group page lists the verbs in: the lifecycle
// an operator meets, then help.
var assetsVerbOrder = []string{"fetch", "verify", "status", "clean", "help"}

// assetsVerb is one row of the group's table.
type assetsVerb struct {
	// summary is the COMMANDS block's description column.
	summary string
	// description is the sentence the verb's own NAME line carries.
	description string
	// examples is `<verb> -h`'s EXAMPLES block.
	examples []string
	// flags registers this verb's OWN flags on fs. The group's -dir is already
	// there; a verb must never register one of those.
	flags func(fs *flag.FlagSet)
	// run is the verb's body, taking the resolved asset root.
	run func(dir string, rest []string, stdout, stderr io.Writer) int
}

// assetsVerbs is the group's table. It is DATA; init assigns the bodies, so a
// literal that a body reads back cannot be an initialization cycle.
var assetsVerbs = map[string]assetsVerb{
	"fetch": {
		summary:     "download, verify, extract and carve every asset",
		description: "Download, verify, extract and carve every asset.",
		examples: []string{
			"  aiboxd assets fetch",
			"  aiboxd assets fetch -dry-run",
			"  aiboxd assets fetch -force",
		},
		flags: registerFetchFlags,
	},
	"verify": {
		summary:     "hash-check every asset; no network, no writes",
		description: "Hash-check every asset; no network, no writes.",
		examples:    []string{"  aiboxd assets verify"},
		flags:       registerVerifyFlags,
	},
	"status": {
		summary:     "report each asset as present/absent and hash-match/mismatch",
		description: "Report each asset as present/absent and hash-match/mismatch.",
		examples: []string{
			"  aiboxd assets status",
			"  aiboxd assets -dir /srv/aiboxd/assets status",
		},
		flags: registerStatusFlags,
	},
	"clean": {
		summary:     "remove what fetch produced; keeps DIR and the archives unless -all",
		description: "Remove what fetch produced; keeps DIR and the archives unless -all.",
		examples: []string{
			"  aiboxd assets clean",
			"  aiboxd assets clean -all",
		},
		flags: registerCleanFlags,
	},
	"help": {
		summary:     "print this page, or one verb's page",
		description: "Print the group's page, or VERB's own page.",
		examples: []string{
			"  aiboxd assets help",
			"  aiboxd assets help clean",
		},
	},
}

// init binds each verb's body. See the note on assetsVerbs: assigning the bodies
// here keeps the literal free of every reference to itself.
func init() {
	for name, run := range map[string]func(string, []string, io.Writer, io.Writer) int{
		"fetch":  cmdFetch,
		"verify": cmdVerify,
		"status": cmdStatus,
		"clean":  cmdClean,
		"help":   runAssetsHelp,
	} {
		v := assetsVerbs[name]
		v.run = run
		assetsVerbs[name] = v
	}
}

// assetsVerbNames lists the table's keys in render order, with any name missing
// from the order list appended so it is still listed (and still dispatched).
func assetsVerbNames() []string {
	names := make([]string, 0, len(assetsVerbs))
	for _, name := range assetsVerbOrder {
		if _, ok := assetsVerbs[name]; ok {
			names = append(names, name)
		}
	}
	for name := range assetsVerbs {
		if !contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

// --- flags -------------------------------------------------------------------

// assetsGroupFlagSet is the group's own registration: the asset root, and the
// -config the root accepts on either side of a group name.
//
// IT IS THE PARSE TARGET, unlike sandbox's group set. The provisioner has no
// configuration chain to walk (no -backend, no config file keys of its own), so
// the set the page is rendered from is the set that is parsed, and -dir cannot
// be written anywhere nobody reads. -config is registered because a group inside
// aiboxd accepts it (splitRootConfig moves it to the root's argv), and a token
// the parser accepts but the page omits is the lie this avoids.
func assetsGroupFlagSet() *flag.FlagSet {
	fs := flag.NewFlagSet(assetsBinary, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.String("dir", assetsDefaultDir, "assets root, relative to the working directory; either side of the verb")
	fs.String("config", "", "TOML settings file; either side of the verb")
	return fs
}

// assetsVerbFlagSet is a verb's page: the group's flags plus its own.
func assetsVerbFlagSet(verb string) *flag.FlagSet {
	fs := assetsGroupFlagSet()
	if v, ok := assetsVerbs[verb]; ok && v.flags != nil {
		v.flags(fs)
	}
	return fs
}

// registerFetchFlags, registerVerifyFlags, registerStatusFlags and
// registerCleanFlags are each verb's OWN registration. They are production code
// rather than test fixtures so the page a reader sees and the set the parser
// uses cannot be given different flags.
func registerFetchFlags(fs *flag.FlagSet) {
	fs.Bool("force", false, "re-download even when the installed file matches its hash")
	fs.Bool("dry-run", false, "print what would be done and do nothing")
}

func registerVerifyFlags(fs *flag.FlagSet) {}

func registerStatusFlags(fs *flag.FlagSet) {}

func registerCleanFlags(fs *flag.FlagSet) {
	fs.Bool("all", false, "also remove the downloaded input archives; the next fetch then requires network")
}

// subcommandFlagSets is each verb's parse set, keyed by name, built the way the
// command builds it. It is the one source the pages take their OPTIONS block
// from.
func subcommandFlagSets() map[string]*flag.FlagSet {
	out := make(map[string]*flag.FlagSet, len(assetsVerbs))
	for name := range assetsVerbs {
		if name == "help" {
			continue
		}
		out[name] = assetsVerbFlagSet(name)
	}
	return out
}

// --- pages -------------------------------------------------------------------

// assetsGroupSections is the group page's body, in order. It is the same
// document shape as `aiboxd sandbox`'s: a COMMANDS block where a command page
// has its own options.
func assetsGroupSections(group *flag.FlagSet) []cliui.Section {
	labels, descs := assetsVerbColumns()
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

// assetsVerbColumns is the COMMANDS block's two columns, in listing order.
func assetsVerbColumns() (labels, descs []string) {
	for _, name := range assetsVerbNames() {
		labels = append(labels, name)
		descs = append(descs, assetsVerbs[name].summary)
	}
	return labels, descs
}

// assetsGroupUsage is `aiboxd assets help`: the group's own page.
func assetsGroupUsage() string {
	return cliui.ManualPage(assetsGroupSections(assetsGroupFlagSet())...)
}

// AssetsGroupUsage is assetsGroupUsage for the root's dispatch table, which lives
// in another package and needs the page to answer `aiboxd help assets`.
func AssetsGroupUsage() string {
	return assetsGroupUsage()
}

// assetsVerbUsage is `<verb> -h`: the verb's own page, through the shared
// renderer, carrying exactly the flags that verb parses.
func assetsVerbUsage(verb string) string {
	v := assetsVerbs[verb]
	return cliui.CommandPage(assetsBinary, assetsPathPrefix, verb, v.description,
		assetsVerbFlagSet(verb), nil, "OPTIONS", nil, nil,
		v.examples, []string{"  aiboxd(8), aiboxd.service(5)"})
}

// assetsPage is the page a name belongs to: the group's for "" and "help", the
// verb's otherwise. Every path that prints a page funnels here, so `assets
// help`, `<verb> -h` and a usage error cannot print two different texts.
func assetsPage(name string) string {
	if name == "" || name == "help" {
		return assetsGroupUsage()
	}
	return assetsVerbUsage(name)
}

// --- dispatch ----------------------------------------------------------------

// runAssetsHelp is the `help` verb: `assets help [VERB]`.
func runAssetsHelp(_ string, rest []string, stdout, stderr io.Writer) int {
	if len(rest) == 0 {
		fmt.Fprint(stdout, assetsGroupUsage())
		return 0
	}
	want := rest[0]
	if _, ok := assetsVerbs[want]; !ok {
		fmt.Fprintf(stderr, "aiboxd: no such assets verb %q\n\n", want)
		fmt.Fprint(stderr, assetsGroupUsage())
		return 2
	}
	fmt.Fprint(stdout, assetsVerbUsage(want))
	return 0
}

// Assets is `aiboxd assets`: the group's entry point in the root's dispatch
// table. It is exported because the table lives in cmd/aiboxd.
//
// The shape is `aiboxd assets [GLOBAL OPTIONS] VERB [ARGS]`. The verb is the
// first token that is neither a flag nor a flag's value; the group's flags may
// appear on EITHER side of it, because parseAssetsArgs parses before+after as one
// argv. A bare `assets`, and `assets help`, print the group's page.
func Assets(args []string, stdout, stderr io.Writer) int {
	verb, before, after := splitAssetsArgs(args)

	if verb == "" || verb == "help" {
		return assetsHelpPage(verb, before, after, stdout, stderr)
	}
	v, ok := assetsVerbs[verb]
	if !ok {
		fmt.Fprintf(stderr, "aiboxd: no such assets verb %q\n\n", verb)
		fmt.Fprint(stderr, assetsGroupUsage())
		return exitUsage
	}

	dir, help, code := parseAssetsArgs(verb, before, after, stdout, stderr)
	if code >= 0 {
		return code
	}
	if help {
		fmt.Fprint(stdout, assetsVerbUsage(verb))
		return exitOK
	}
	return v.run(dir, after, stdout, stderr)
}

// THE HELP POLICY, the same one the sandbox group states (cmd/aiboxd/sandbox.go):
//
//   - help wins over the sibling flags: `assets clean -h -all=maybe` prints the
//     page, and `assets -h` prints the group's.
//   - but only AFTER the flags written alongside it have been PARSED, so a page
//     is never printed for a command line the parser would reject.
//   - the group's `-h` is answered by the group, because the root's shortcut
//     fires only for a flat command.
//
// A BARE GROUP IS A USAGE ERROR, not a help request. That is the one place this
// group differs from `sandbox`, and it follows the provisioner it replaces: bare
// `assets` did nothing and said so with 2, so a script that forgot the verb
// failed instead of printing a page and reporting success. `assets help` and
// `assets -h` remain the two ways to ask for the page on purpose.
func assetsHelpPage(verb string, before, after []string, stdout, stderr io.Writer) int {
	wantVerb := ""
	flags := after
	if verb == "help" && len(flags) > 0 && !strings.HasPrefix(flags[0], "-") {
		wantVerb = flags[0]
		flags = flags[1:]
	}

	// The flags beside the page are still checked: same split, same parser, and
	// an unknown flag is a usage error just as it is for a run.
	args := append(append([]string{}, before...), flags...)
	_, helpFlag, code := parseAssetsArgs("", args, nil, stdout, stderr)
	if code >= 0 {
		return code
	}

	// No verb, no -h: nothing was asked for. The page goes to stderr with the
	// usage code, so "I forgot the verb" is distinguishable from "show me the
	// manual" in a script.
	if verb == "" && !helpFlag {
		fmt.Fprint(stderr, assetsGroupUsage())
		return exitUsage
	}

	if wantVerb != "" {
		if _, ok := assetsVerbs[wantVerb]; !ok {
			fmt.Fprintf(stderr, "aiboxd: no such assets verb %q\n\n", wantVerb)
			fmt.Fprint(stderr, assetsGroupUsage())
			return exitUsage
		}
		fmt.Fprint(stdout, assetsVerbUsage(wantVerb))
		return exitOK
	}
	fmt.Fprint(stdout, assetsGroupUsage())
	return exitOK
}

// parseAssetsArgs parses the group's flags (plus the verb's own, when the group
// page is not the target) and returns the resolved -dir and whether -h was
// asked for. A non-negative third return is the exit code to use instead.
//
// THE VALUE IS READ AFTER Parse, never before: reading it while building the set
// hands every verb the DEFAULT no matter what -dir said, which is the defect that
// once made `assets clean -dir /tmp/x` clean the working directory's tree
// instead (see main_guard_test.go).
func parseAssetsArgs(verb string, before, after []string, stdout, stderr io.Writer) (dir string, help bool, code int) {
	fs := assetsGroupFlagSet()
	help = false
	fs.BoolVar(&help, "h", false, "print this page")
	fs.BoolVar(&help, "help", false, "print this page")
	if verb != "" {
		if v, ok := assetsVerbs[verb]; ok && v.flags != nil {
			v.flags(fs)
		}
	}

	args := append(append([]string{}, before...), after...)
	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(stderr, "aiboxd assets: %v\n\n%s", err, assetsPage(verb))
		return "", false, exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "aiboxd assets: unexpected argument %q\n\n%s",
			fs.Arg(0), assetsPage(verb))
		return "", false, exitUsage
	}
	// Read AFTER Parse. See the note above.
	dir = fs.Lookup("dir").Value.(flag.Getter).Get().(string)
	return dir, help, -1
}

// parseAssetsVerb is parseAssetsArgs for a verb body that needs the PARSED SET
// (`clean` reads -all, `fetch` reads -force and -dry-run). It returns the same
// set the parser used, so a value is read from the place it was bound.
func parseAssetsVerb(verb string, args []string, stdout, stderr io.Writer) (*flag.FlagSet, bool, int) {
	fs := assetsGroupFlagSet()
	help := false
	fs.BoolVar(&help, "h", false, "print this page")
	fs.BoolVar(&help, "help", false, "print this page")
	if v, ok := assetsVerbs[verb]; ok && v.flags != nil {
		v.flags(fs)
	}
	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(stderr, "aiboxd assets %s: %v\n\n%s", verb, err, assetsVerbUsage(verb))
		return nil, false, exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "aiboxd assets %s: unexpected argument %q\n\n%s",
			verb, fs.Arg(0), assetsVerbUsage(verb))
		return nil, false, exitUsage
	}
	return fs, help, -1
}

// splitAssetsArgs finds the VERB: the first token that is neither a flag nor a
// flag's value. A non-boolean flag written without "=" consumes the next token,
// which is the flag package's own rule, so `-dir X fetch` does not read X as the
// verb.
func splitAssetsArgs(args []string) (verb string, before, after []string) {
	fs := assetsGroupFlagSet()
	bools := map[string]bool{"h": true, "help": true}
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
		if hasEq || bools[name] || isBoolFlag(fs, name) {
			continue
		}
		if i+1 < len(args) {
			i++
			before = append(before, args[i])
		}
	}
	return "", args, nil
}

// isBoolFlag reports whether a registered flag takes no value.
func isBoolFlag(fs *flag.FlagSet, name string) bool {
	f := fs.Lookup(name)
	if f == nil {
		return false
	}
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}
