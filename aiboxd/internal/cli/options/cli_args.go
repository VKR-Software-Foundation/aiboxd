package options

import (
	"strings"
)

//
// It is separate from the dispatch table because that split is a rule about
// argv shape, not about which verbs exist — and it is the rule an operator's
// `aiboxd -config x status` turns on.

// It exists for `version` alone, which must not read a config file and must not
// fail because one was passed after the command name. It is a REMOVAL and not a
// parse so a value that looks like a flag (`-config -weird`) cannot be mistaken
// for one.
func DropConfigFlag(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-"+configFlag || a == "--"+configFlag {
			i++ // skip the value too
			continue
		}
		if strings.HasPrefix(a, "-"+configFlag+"=") || strings.HasPrefix(a, "--"+configFlag+"=") {
			continue
		}
		out = append(out, a)
	}
	return out
}

// splitRootConfig pulls every -config <path> out of a command's argv, wherever it
// was written, and returns it as the ROOT's argv.
//
// THE GROUP ACCEPTS IT ON EITHER SIDE. `aiboxd -config X sandbox list` and
// `aiboxd sandbox -config X list` are the same request: the root's splitRootArgs
// only claims the flags before the command, and a `sandbox` invocation that left
// the second spelling unread would accept a flag it then ignored. -config is one
// setting with one reader (resolveConfig), so wherever it appears it is moved to
// where that reader looks.
//
// Only `-config` is moved: it is the ROOT's flag. Everything else stays in the
// command's argv, where the command's own set parses it.
func SplitRootConfig(args []string) (root, rest []string) {
	rest = make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-"+configFlag || a == "--"+configFlag {
			root = append(root, a)
			if i+1 < len(args) {
				i++
				root = append(root, args[i])
			}
			continue
		}
		if strings.HasPrefix(a, "-"+configFlag+"=") || strings.HasPrefix(a, "--"+configFlag+"=") {
			root = append(root, a)
			continue
		}
		rest = append(rest, a)
	}
	return root, rest
}

// sandboxVerbFlags is what resolveConfigWith's set holds BEYOND the daemon's own:
// a verb's flags and the -h pair. The registration a caller passes fills it, and
// resolveConfigWith hands the same pointer back, so the values are read from the
// place they were bound.
type SandboxVerbFlags struct {
	Create *SandboxCreateOptions
	JSON   bool
	Help   bool
}

// The rule is positional and deliberately simple: a root flag is one that appears
// BEFORE the first non-flag token. That is the shape the usage text documents
// (`aiboxd -config /etc/... run`), and refusing anything else is a usage error
// rather than a guess — `aiboxd run -config x` would otherwise silently look for
// a config file at a path the operator did not intend.
func SplitRootArgs(args []string) (root, rest []string) {
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i:]...)
			return root, rest
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			break
		}
		// -config takes a value: either "=value" or the next argument.
		if a == "-"+configFlag || a == "--"+configFlag {
			root = append(root, a)
			if i+1 < len(args) {
				root = append(root, args[i+1])
				i += 2
				continue
			}
			i++
			continue
		}
		if strings.HasPrefix(a, "-"+configFlag+"=") || strings.HasPrefix(a, "--"+configFlag+"=") {
			root = append(root, a)
			i++
			continue
		}
		// An unknown ROOT flag: hand it to the command unchanged, where the run
		// flag set will reject it as usage with its own message.
		break
	}
	return root, args[i:]
}
