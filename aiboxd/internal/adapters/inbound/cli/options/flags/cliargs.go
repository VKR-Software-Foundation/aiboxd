package flags

import (
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options/model"
)

// DropConfigFlag removes -config from args.
func DropConfigFlag(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-"+configFlag || a == "--"+configFlag {
			i++
			continue
		}
		if strings.HasPrefix(a, "-"+configFlag+"=") || strings.HasPrefix(a, "--"+configFlag+"=") {
			continue
		}
		out = append(out, a)
	}
	return out
}

// SplitRootConfig pulls every -config <path> out of a command's argv.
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

// SandboxVerbFlags is what ResolveConfigWith's set holds BEYOND the daemon's own.
type SandboxVerbFlags struct {
	Create *model.SandboxCreateOptions
	JSON   bool
	Help   bool
}

// SplitRootArgs splits root flags from the command's argv.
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
		break
	}
	return root, args[i:]
}
