package options

import (
	"flag"
	"slices"
	"strings"
)

// splitNameArg pulls a leading NAME out of a verb's argv, returning it and the
// remaining flag tokens.
//
// It exists because the flag package stops parsing at the first non-flag token, so
// `sandbox get sb-1 -json` would leave -json as an argument. The name is an
// ARGUMENT rather than a flag value, so it is removed first and everything else is
// parsed as flags.
//
// THE NAME IS THE FIRST POSITIONAL TOKEN, and the flags around it keep their own
// values. Skipping over flags to find it would make the search itself consume a
// value: `sandbox stop -h -dns 192.0.2.53` has no name, and a version that walked
// past -h and -dns would hand 192.0.2.53 back as the name while leaving -dns with
// nothing to read. So the walk is over the flags in ORDER, each one keeping its
// own operand, and the first token that is not a flag-or-its-operand is the name.
func SplitNameArg(args []string, fs *flag.FlagSet) (names, rest []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" || a == "--" {
			out := slices.Clone(args[:i])
			return []string{a}, append(out, args[i+1:]...)
		}
		name, _, hasEq := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if hasEq || IsBoolFlag(fs, name) {
			continue
		}
		// A non-boolean flag written without "=" owns the next token: it is the
		// flag's VALUE, not the name.
		if i+1 < len(args) {
			i++
		}
	}
	return nil, slices.Clone(args)
}
