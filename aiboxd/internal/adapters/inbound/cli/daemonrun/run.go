package daemonrun

import (
	"fmt"
	"io"
	"os"

	"aiboxd/internal/adapters/inbound/cli/options"
)

// This file is `aiboxd run`'s ENTRY POINT.
//
// It is the parse, and nothing else: the flag set is `run`'s own (every daemon
// flag, and no verb's), the configuration chain resolves it, and daemonMain makes
// the startup decision. Splitting it this way is what lets a test drive the
// command without a terminal and what keeps a usage error answered before a
// backend is opened.

// Run is `aiboxd run`: the daemon in the foreground.
//
// It returns the process exit code. A failure is printed by the caller in the one
// "FAILED: %v" shape every command uses.
func Run(args []string, stdout, stderr io.Writer) int {
	rootArgs, rest := options.SplitRootArgs(args)
	for _, a := range rest {
		if a == "--" {
			break
		}
		if a == "-h" || a == "-help" || a == "--help" {
			fmt.Fprint(stdout, options.RunUsage())
			return options.ExitOK
		}
	}

	opts, root, err := options.ResolveConfig(rootArgs, rest, os.LookupEnv)
	if err != nil {
		return options.ExitFor(stderr, err)
	}
	if err := daemonMain(opts, root, stderr); err != nil {
		return options.Fail(stderr, err)
	}
	return options.ExitOK
}
