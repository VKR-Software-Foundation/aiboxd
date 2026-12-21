package flags

import (
	"errors"
	"flag"
	"fmt"
	"slices"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options/model"
)

// SplitExecArgsWithFlags splits an exec argv.
func SplitExecArgsWithFlags(args []string, verb string, fs *flag.FlagSet, label, usage string) (name string, argv []string, head []string, err error) {
	sep := slices.Index(args, "--")
	if sep < 0 {
		if WantsHelp(args) {
			return "", nil, slices.Clone(args), nil
		}
		return "", nil, nil, model.UsageErr(fmt.Errorf("`%s` needs -- before the command: %s",
			label, usage))
	}
	if sep+1 >= len(args) {
		return "", nil, nil, model.UsageErr(fmt.Errorf("`%s` needs a command after --", label))
	}
	name, head, err = LastPositionalWith(fs, args[:sep])
	if err != nil {
		return "", nil, nil, err
	}
	if name == "" {
		return "", nil, nil, model.UsageErr(errors.New(usage))
	}
	return name, args[sep+1:], head, nil
}

// LastPositionalWith reports which token of a head would be the flag package's
// one remaining argument, and returns the head WITHOUT it.
func LastPositionalWith(fs *flag.FlagSet, head []string) (name string, rest []string, err error) {
	rest = make([]string, 0, len(head))
	for i := 0; i < len(head); i++ {
		a := head[i]
		if !strings.HasPrefix(a, "-") || a == "-" {
			if name != "" {
				return "", nil, model.UsageErr(fmt.Errorf("unexpected argument %q: only one NAME is accepted", a))
			}
			name = a
			continue
		}
		rest = append(rest, a)
		flagName, _, hasEq := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if hasEq || IsBoolFlag(fs, flagName) {
			continue
		}
		if i+1 >= len(head) {
			return "", nil, model.UsageErr(fmt.Errorf("flag needs an argument: -%s", flagName))
		}
		i++
		rest = append(rest, head[i])
	}
	return name, rest, nil
}

// WantsHelp reports whether argv asks for a page.
func WantsHelp(args []string) bool {
	for _, a := range args {
		if a == "--" {
			return false
		}
		if a == "-h" || a == "--h" || a == "-help" || a == "--help" {
			return true
		}
	}
	return false
}

// SandboxQuietFlag is the ids-only switch on list and get.
const SandboxQuietFlag = "q"

// IsBoolFlag reports whether a flag called name takes NO value.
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
