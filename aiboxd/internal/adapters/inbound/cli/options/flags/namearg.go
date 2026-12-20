package flags

import (
	"flag"
	"slices"
	"strings"
)

// SplitNameArg pulls a leading NAME out of a verb's argv, returning it and the
// remaining flag tokens.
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
		if i+1 < len(args) {
			i++
		}
	}
	return nil, slices.Clone(args)
}
