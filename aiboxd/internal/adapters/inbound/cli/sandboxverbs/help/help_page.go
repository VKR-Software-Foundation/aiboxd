package help

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/flags"
)

// This file renders the sandbox GROUP's pages and finds the verb in an argv.
//
// It is separate from sandbox.go because answering `-h` is a different job from
// running a verb: a page is printed without wiring anything, and the split that
// finds the verb runs before an invocation exists. Keeping them here means the
// dispatch table and the invocation construction do not interleave with the page
// text.

// HelpPage prints the group page or a verb's page, after parsing and
// validating the flags written beside the request.
func HelpPage(verb string, before, after []string, stdout, stderr io.Writer) int {
	wantVerb := ""
	flags := after
	if verb == "help" {
		// `help`'s own argv is an OPTIONAL verb followed by whatever flags were
		// written beside it. Resolve a known verb name FIRST; anything else is a
		// flag, and the chain below decides whether it parses.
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
		if !hasVerb(wantVerb) {
			return options.ExitFor(stderr, options.UsageErr(fmt.Errorf("no such sandbox verb %q", wantVerb)))
		}
		fmt.Fprint(stdout, VerbUsage(wantVerb))
		return options.ExitOK
	}
	fmt.Fprint(stdout, GroupUsage())
	return options.ExitOK
}

// SplitArgs finds the VERB: the first token that is neither a flag nor a
// flag's value.
//
// The rule is the one internal/adapters/outbound/host/assets/cli's SplitArgs
// implements, and it is stated in BOTH places because the two packages cannot
// share it: the assets CLI must not import this package, so sharing would drag
// this command's internals into a library package. Each file states the rule, and
// a test on either side pins it (`TestSandboxGroupFlagsAfterTheVerbTakeEffect`
// here, `TestDirIsAcceptedOnEitherSideOfTheVerb` there). A change to one without
// the other is the drift those two tests are for.
//
// A flag consumes the next token as its value only when written without "=" and
// it is not a boolean, which is the flag package's own rule. This must not read
// `sandbox -backend real list`'s "real" as the verb.
func SplitArgs(args []string) (verb string, before, after []string) {
	fs, _ := flags.GroupFlagSet()
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			// A separator with no verb yet: what follows is the verb, at the
			// caller's explicit request.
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
		if hasEq || IsBoolFlag(fs, name) {
			continue
		}
		// A non-boolean flag written without "=" takes the next token.
		if i+1 < len(args) {
			i++
			before = append(before, args[i])
		}
	}
	return "", args, nil
}

// IsBoolFlag is options' argv-splitting rule under this package's name, so the
// group's pages and the shared splitter cannot disagree about which flags swallow
// the next token.
func IsBoolFlag(fs *flag.FlagSet, name string) bool { return options.IsBoolFlag(fs, name) }
