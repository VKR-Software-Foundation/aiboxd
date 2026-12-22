package completion

import (
	"fmt"
	"io"
	"strings"

	"aiboxd/internal/adapters/inbound/cli/options"
)

// This package prints static shell completion scripts for aiboxd. The scripts
// are generated from the same dispatch, verb and flag tables the binary parses,
// so a new command or flag cannot drift out of the completion surface.

var (
	rootTable   func() (names, descs []string)
	rootAliases map[string]string
)

// Register installs the root dispatch table and hidden aliases for both the
// top-level manual page and the completion scripts. It is called from the root
// package's init so both read the same data without this subpackage importing
// its slice root.
func Register(table func() (names, descs []string), aliases map[string]string) {
	rootTable = table
	rootAliases = aliases
	options.SetRootHelpTable(table)
}

// Usage is `aiboxd completion -h`.
func Usage() string {
	fs := options.NewFlagSet()
	fs.String(options.ConfigFlagName(), "", "TOML settings file (accepted, unused here)")
	fs.Bool("h", false, "print this page")
	fs.Bool("help", false, "print this page")
	return options.PlainCommandPage("completion",
		"Print a static shell completion script for bash, zsh or fish.",
		fs, []string{
			"  aiboxd completion bash",
			"  eval \"$(aiboxd completion bash)\"",
			"  source <(aiboxd completion zsh)",
			"  aiboxd completion fish | source",
		})
}

// Run is `aiboxd completion <bash|zsh|fish>`.
func Run(args []string, stdout, stderr io.Writer) int {
	args = options.DropConfigFlag(args)
	for _, a := range args {
		if a == "-h" || a == "-help" || a == "--help" {
			fmt.Fprint(stdout, Usage())
			return options.ExitOK
		}
	}
	if len(args) == 0 {
		return options.UsageError(stderr, "completion", "shell required: bash, zsh or fish")
	}
	if len(args) > 1 {
		return options.UsageError(stderr, "completion", fmt.Sprintf("unexpected argument %q", args[1]))
	}
	spec := buildSpec()
	switch args[0] {
	case "bash":
		fmt.Fprint(stdout, bashScript(spec))
		return options.ExitOK
	case "zsh":
		fmt.Fprint(stdout, zshScript(spec))
		return options.ExitOK
	case "fish":
		fmt.Fprint(stdout, fishScript(spec))
		return options.ExitOK
	default:
		return options.UsageError(stderr, "completion", fmt.Sprintf("unsupported shell %q (want bash, zsh or fish)", args[0]))
	}
}

func shellSingleQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func fishQuote(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "'", "\\'")
	return "'" + s + "'"
}
