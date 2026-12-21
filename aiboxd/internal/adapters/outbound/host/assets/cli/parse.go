package cli

import (
	"flag"
	"fmt"
	"io"
	"strings"
)

// SplitArgs finds the VERB: the first token that is neither a flag nor a flag's
// value. A non-boolean flag written without "=" consumes the next token, which
// is the flag package's own rule, so `-dir X fetch` does not read X as the verb.
func SplitArgs(args []string) (verb string, before, after []string) {
	fs := groupFlagSet()
	for _, v := range verbs {
		if v.flags != nil {
			v.flags(fs)
		}
	}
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

// ParseArgs parses the group's flags (plus the verb's own, when the group page
// is not the target) and returns the resolved -dir and whether -h was asked
// for. A non-negative third return is the exit code to use instead.
//
// THE VALUE IS READ AFTER Parse, never before: reading it while building the
// set hands every verb the DEFAULT no matter what -dir said.
func ParseArgs(verb string, before, after []string, stdout, stderr io.Writer) (dir string, help bool, code int) {
	fs := groupFlagSet()
	help = false
	fs.BoolVar(&help, "h", false, "print this page")
	fs.BoolVar(&help, "help", false, "print this page")
	if verb != "" {
		if v, ok := verbs[verb]; ok && v.flags != nil {
			v.flags(fs)
		}
	}

	args := append(append([]string{}, before...), after...)
	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(stderr, "aiboxd assets: %v\n\n%s", err, Page(verb))
		return "", false, ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "aiboxd assets: unexpected argument %q\n\n%s",
			fs.Arg(0), Page(verb))
		return "", false, ExitUsage
	}
	// Read AFTER Parse. See the note above.
	dir = fs.Lookup("dir").Value.(flag.Getter).Get().(string)
	return dir, help, -1
}

// ParseVerb is ParseArgs for a verb body that needs the PARSED SET (`clean`
// reads -all, `fetch` reads -force and -dry-run). It returns the same set the
// parser used, so a value is read from the place it was bound.
func ParseVerb(verb string, args []string, stdout, stderr io.Writer) (*flag.FlagSet, bool, int) {
	fs := groupFlagSet()
	help := false
	fs.BoolVar(&help, "h", false, "print this page")
	fs.BoolVar(&help, "help", false, "print this page")
	if v, ok := verbs[verb]; ok && v.flags != nil {
		v.flags(fs)
	}
	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(stderr, "aiboxd assets %s: %v\n\n%s", verb, err, VerbUsage(verb))
		return nil, false, ExitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "aiboxd assets %s: unexpected argument %q\n\n%s",
			verb, fs.Arg(0), VerbUsage(verb))
		return nil, false, ExitUsage
	}
	return fs, help, -1
}

// BoolValue reads a boolean flag's value from the set it was parsed into.
func BoolValue(fs *flag.FlagSet, name string) bool {
	f := fs.Lookup(name)
	if f == nil {
		return false
	}
	g, ok := f.Value.(flag.Getter)
	if !ok {
		return false
	}
	b, _ := g.Get().(bool)
	return b
}
