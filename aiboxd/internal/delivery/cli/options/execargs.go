package options

import (
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"
)

// This file is the ARGV splitting both `exec` surfaces share: the in-process
// `sandbox exec` and the daemon's top-level `exec`.
//
// It lives in options rather than either verb because the two verbs are in
// different packages and neither may import the other; the rule they agree on —
// "the tokens before `--` are the flag set's and the name, in either order" — has
// to be one implementation, or `sandbox exec -backend=fake sb-1 -- cmd` and
// `exec -backend=fake sb-1 -- cmd` drift.

// SplitExecArgsWithFlags splits an exec argv.
//
// `label` is the two-word command that appears in the first error ("`<label>`
// needs ..."), and `usage` is the one-line usage the other two errors quote.
func SplitExecArgsWithFlags(args []string, verb string, fs *flag.FlagSet, label, usage string) (name string, argv []string, head []string, err error) {
	sep := slices.Index(args, "--")
	if sep < 0 {
		// A page request needs no guest command: `sandbox exec -h` is a request for
		// the page, and the separator is a fact about the ARGV rather than about
		// the page. Any other missing separator is the usage error below.
		if WantsHelp(args) {
			return "", nil, slices.Clone(args), nil
		}
		return "", nil, nil, UsageErr(fmt.Errorf("`%s` needs -- before the command: %s",
			label, usage))
	}
	// The tokens before the separator are the command's flags and the NAME, in
	// either order: `sandbox exec -backend=fake sb-1 -- cmd` is as valid as
	// `sandbox -backend=fake exec sb-1 -- cmd`. They are returned unsplit so the
	// CALLER parses them on its own flag set — parsing them here would fill a
	// throwaway set and drop what the operator typed.
	if sep+1 >= len(args) {
		return "", nil, nil, UsageErr(fmt.Errorf("`%s` needs a command after --", label))
	}
	name, head, err = LastPositionalWith(fs, args[:sep])
	if err != nil {
		return "", nil, nil, err
	}
	if name == "" {
		return "", nil, nil, UsageErr(errors.New(usage))
	}
	return name, args[sep+1:], head, nil
}

// LastPositionalWith reports which token of a head would be the flag package's
// one remaining argument, and returns the head WITHOUT it, ready for parsing,
// against an explicit flag set.
//
// The flag package stops at its first positional, so the name is the last token
// that is neither a flag nor a flag's value. A boolean flag (or one written with
// "=") consumes nothing, which is why isBoolFlag decides here too.
func LastPositionalWith(fs *flag.FlagSet, head []string) (name string, rest []string, err error) {
	rest = make([]string, 0, len(head))
	for i := 0; i < len(head); i++ {
		a := head[i]
		rest = append(rest, a)
		if !strings.HasPrefix(a, "-") || a == "-" {
			// A positional. Anything after it is the caller's mistake, and the
			// parse below reports it as such.
			continue
		}
		flagName, _, hasEq := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if hasEq || IsBoolFlag(fs, flagName) {
			continue
		}
		if i+1 < len(head) {
			i++
			rest = append(rest, head[i])
		}
	}
	// The name is the LAST positional-shaped token; everything else in rest is a
	// flag or a flag's value.
	for i := len(rest) - 1; i >= 0; i-- {
		if strings.HasPrefix(rest[i], "-") && rest[i] != "-" {
			continue
		}
		name = rest[i]
		return name, append(slices.Clone(rest[:i]), rest[i+1:]...), nil
	}
	return "", rest, nil
}

// WantsHelp reports whether argv asks for a page: -h, -help or --help anywhere
// before a `--`.
func WantsHelp(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "-h" || a == "-help" || a == "--help" {
			return true
		}
	}
	return false
}

// SandboxQuietFlag is the ids-only switch on list and get. It is NOT status's
// quietFlag (-quiet, a different command's spelling of a different idea), so the
// two cannot be confused by a reader or by a future rename.
const SandboxQuietFlag = "q"

// isBoolFlag reports whether a flag called name takes NO value, so an argv
// splitter knows whether the next token belongs to it.
//
// THE HELP PAIR IS ALWAYS BOOLEAN. -h and -help are not registered on a group's
// page set (a group page documents settings, not the page request), but they ARE
// on every argv: `sandbox stop -h -dns 192.0.2.53` must split -h from -dns, and a
// version of this that consulted the set alone would let -h swallow -dns and make
// 192.0.2.53 the verb.
func IsBoolFlag(fs *flag.FlagSet, name string) bool {
	switch name {
	case "h", "help":
		return true
	}
	f := fs.Lookup(name)
	if f == nil {
		return false
	}
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}
