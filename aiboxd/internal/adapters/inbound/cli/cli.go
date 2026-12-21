package cli

import (
	"fmt"
	"io"
	"os"

	"aiboxd/internal/adapters/inbound/cli/configcmd"
	"aiboxd/internal/adapters/inbound/cli/daemonrun"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs"
	"aiboxd/internal/adapters/inbound/cli/install"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs"
	"aiboxd/internal/adapters/inbound/cli/sdkcmd"
	"aiboxd/internal/adapters/inbound/cli/statuscmd"
	"aiboxd/internal/adapters/outbound/host/assets"
)

// This file is the command surface: `aiboxd [-config <path>] <command> [flags]`.
//
// It is the DISPATCH only. Each command's body lives in its own package under
// internal/adapters/inbound/cli, and this file names them; that is what keeps the tree one level
// deep in every direction and lets a reader open `internal/adapters/inbound/cli/statuscmd` to see
// everything `status` does.
//
// THE EXIT CODES are `host/assets`', verbatim, because a caller has to tell the
// three apart without parsing English:
//
//	0  the command succeeded
//	1  the command ran and failed (a missing asset, a bad config, a refused bind)
//	2  USAGE: the command line itself was wrong (unknown command, unknown flag)
//
// A usage error is never 1: a retry policy that retries on 1 would loop forever on a
// typo, and a `systemd` Restart=on-failure would restart a command that did not
// exist.
// exitOK, exitFail and exitUsage are options' words under the root's names, so
// the dispatcher and the verb packages cannot disagree about a code.
const (
	exitOK    = options.ExitOK
	exitFail  = options.ExitFail
	exitUsage = options.ExitUsage
)

// command is one entry in the dispatch table.
type command struct {
	// summary is the one-line description in the COMMANDS section of
	// `aiboxd help`. It is a phrase, not a sentence: the manual page's column
	// is where terseness is enforced, not the registration.
	summary string
	// usage is what `<cmd> -h` prints. It is the command's OWN page, rendered by
	// the shared manual-page renderer, and it never repeats a flag the command
	// does not take.
	usage func() string
	// run is the command body. It returns the process exit code; errors are
	// printed by the caller as "FAILED: %v" so every failure has one shape.
	run func(args []string, stdout, stderr io.Writer) int
	// runWithStdin is the body of a command that READS this process's stdin, for
	// the same reason the fs and stdin verbs take the reader as a parameter: a
	// test cannot hand the process a second stdin. When it is set the dispatcher
	// prefers it over run, and run stays nil.
	runWithStdin func(args []string, stdin io.Reader, stdout, stderr io.Writer) int
	// group is set for a command that dispatches verbs of its own. Its `<cmd> -h`
	// is NOT answered here: `sandbox create -h` asks about create, and only the
	// group can tell create from the group page.
	group bool
}

// commands is the dispatch table. It is data rather than a switch so the usage text
// and the help subcommand's existence can be ASSERTED against it: a command
// documented but not dispatched, or dispatched but not undocumented, fails a test.
var commands = map[string]command{
	"run": {
		summary: "run the daemon in the foreground",
		usage:   options.RunUsage,
		run:     daemonrun.Run,
	},
	"status": {
		summary: "report daemon state; exit 0 when healthy",
		usage:   statuscmd.Usage,
		run:     statuscmd.Run,
	},
	"version": {
		summary: "print version, toolchain and pinned assets",
		usage:   VersionUsage,
		run:     VersionCmd,
	},
	"create": {
		summary: "create a sandbox on the running daemon",
		usage:   func() string { return daemonverbs.Usage("create") },
		run:     daemonverbs.CreateCmd,
	},
	"list": {
		summary: "list the running daemon's sandboxes",
		usage:   func() string { return daemonverbs.Usage("list") },
		run:     daemonverbs.ListCmd,
	},
	"get": {
		summary: "show one sandbox on the running daemon",
		usage:   func() string { return daemonverbs.Usage("get") },
		run:     daemonverbs.GetCmd,
	},
	"exec": {
		summary: "run a command in a sandbox on the running daemon",
		usage:   func() string { return daemonverbs.Usage("exec") },
		run:     daemonverbs.ExecCmd,
	},
	"stop": {
		summary: "stop a sandbox's session on the running daemon",
		usage:   func() string { return daemonverbs.Usage("stop") },
		run:     daemonverbs.StopCmd,
	},
	"start": {
		summary: "resume a stopped sandbox on the running daemon",
		usage:   func() string { return daemonverbs.Usage("start") },
		run:     daemonverbs.StartCmd,
	},
	"stdin": {
		summary:      "stream stdin into a command on the running daemon",
		usage:        func() string { return daemonverbs.Usage("stdin") },
		runWithStdin: daemonverbs.StdinCmd,
	},
	"logs": {
		summary: "print a command's logs from the running daemon",
		usage:   func() string { return daemonverbs.Usage("logs") },
		run:     daemonverbs.LogsCmd,
	},
	"fs": {
		summary:      "read and write files on the running daemon",
		usage:        daemonverbs.GroupUsage,
		runWithStdin: daemonverbs.FSCmd,
		group:        true,
	},
	"config": {
		summary: "validate a config file and print its parsed values",
		usage:   configcmd.Usage,
		run:     configcmd.Run,
	},
	"sandbox": {
		summary: "drive sandboxes in process, without a daemon",
		usage:   sandboxverbs.GroupUsage,
		run:     sandboxverbs.Run,
		group:   true,
	},
	"assets": {
		summary: "provision the VM assets -backend=real needs",
		usage:   assets.AssetsGroupUsage,
		run:     assetsCmd,
		group:   true,
	},
	"sdk": {
		summary: "report on the pinned @vercel/sandbox dependency",
		usage:   sdkcmd.GroupUsage,
		run:     sdkcmd.Run,
		group:   true,
	},
	"install": {
		summary: "install the binary, unit, config example and assets",
		usage:   install.Usage,
		run:     install.Run,
	},
	"uninstall": {
		summary: "remove exactly what install wrote",
		usage:   install.UninstallUsage,
		run:     install.UninstallRun,
	},
}

// assetsCmd is the `assets` group's entry in the dispatch table. The work lives in
// internal/adapters/outbound/host/assets; this is the three lines that name it, so `aiboxd assets` is
// a group OF THIS BINARY rather than a second binary's argv.
func assetsCmd(args []string, stdout, stderr io.Writer) int {
	return assets.Assets(args, stdout, stderr)
}

// sortedCommandNames is the dispatch table's keys in a stable order.
func sortedCommandNames() []string {
	names := make([]string, 0, len(commands))
	for name := range commands {
		names = append(names, name)
	}
	// Insertion sort: three entries, and the alternative is an import for it.
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
	return names
}

// CommandInfo is the read-only view of one dispatch-table entry.
type CommandInfo struct {
	Summary string
	Usage   func() string
	Group   bool
}

// Commands is the dispatch table's read-only view for tests.
var Commands = func() map[string]CommandInfo {
	out := make(map[string]CommandInfo, len(commands))
	for name, cmd := range commands {
		out[name] = CommandInfo{Summary: cmd.summary, Usage: cmd.usage, Group: cmd.group}
	}
	return out
}()

// commandNames is the dispatch table's keys in a stable order, and their
// summaries, for the root page's COMMANDS section.
func commandNames() (names, descs []string) {
	for _, name := range sortedCommandNames() {
		names = append(names, name)
		descs = append(descs, commands[name].summary)
	}
	return names, descs
}

// usageText is the top-level manual page. It is the table's own command list,
// rendered from the dispatch table and the flag sets the binary actually parses.
func usageText() string {
	return options.RootHelpWithTable(commandNames)
}

// cliMain is the whole binary. It is a function taking its streams so a test can
// run it in-process and read what an operator would see; `main` is the three lines
// that call it with the real ones.
func cliMain(args []string, stdout, stderr io.Writer) int {
	return cliMainWithStdin(args, os.Stdin, stdout, stderr)
}

// cliMainWithStdin is cliMain with the reader the stdin-reading commands consume.
func cliMainWithStdin(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// `-h`, `--help` and `-help` before anything is a request for the top-level
	// help. They are answered here, before the root flags are split, because
	// options.SplitRootArgs would treat them as root flags.
	if len(args) > 0 {
		switch args[0] {
		case "-h", "--help", "-help":
			if len(args) > 1 {
				// A GROUP answers its own -h. `aiboxd -h sandbox` must reach
				// sandboxverbs, which parses the rest of the line and can tell
				// `sandbox -h create` (the verb's page) from `sandbox -h` (the
				// group's).
				cmd, ok := commands[args[1]]
				if !ok {
					return options.UsageError(stderr, args[1], "no such command")
				}
				if cmd.group {
					// Forward the help token into the group's argv: dropping it
					// would turn `aiboxd -h assets clean -all` into `assets clean
					// -all`, which executes the verb instead of printing a page.
					return cliMainWithStdin(append([]string{args[1], "-h"}, args[2:]...), stdin, stdout, stderr)
				}
				fmt.Fprint(stdout, cmd.usage())
				return exitOK
			}
			fmt.Fprint(stdout, usageText())
			return exitOK
		}
	}

	// Split the ROOT's flags from the command. Only -config belongs to the root;
	// everything else belongs to the command that uses it, which is what keeps
	// `aiboxd version -h` from printing the daemon's twenty flags.
	rootArgs, rest := options.SplitRootArgs(args)

	// No command at all is a usage error: it used to run the demo, and that now
	// has a name.
	if len(rest) == 0 {
		return options.UsageError(stderr, "", "")
	}
	if rest[0] == "help" {
		if len(rest) > 1 {
			if rest[1] == "-h" || rest[1] == "--help" || rest[1] == "-help" {
				fmt.Fprint(stdout, options.HelpUsage())
				return exitOK
			}
			if cmd, ok := commands[rest[1]]; ok {
				fmt.Fprint(stdout, cmd.usage())
				return exitOK
			}
			return options.UsageError(stderr, rest[1], "no such command")
		}
		fmt.Fprint(stdout, usageText())
		return exitOK
	}

	name := rest[0]
	cmd, ok := commands[name]
	if !ok {
		return options.UsageError(stderr, name, "")
	}

	// `<cmd> -h` is a request, so it goes to stdout and exits 0. Everything else
	// is the command's own business. It is handled for EVERY FLAT command,
	// including the ones that take no flags of their own.
	//
	// A GROUP is excluded: `sandbox create -h` asks about the create verb, and
	// this loop cannot tell that from a request for the group page.
	if !cmd.group {
		for _, a := range rest[1:] {
			if a == "--" {
				break
			}
			if a == "-h" || a == "-help" || a == "--help" {
				fmt.Fprint(stdout, cmd.usage())
				return exitOK
			}
		}
	}

	// The root's -config has to travel WITH the command: the flag set that
	// consumes it is parsed inside the command, so it is passed positionally.
	//
	// `version` is the exception, and only in one direction: it reads no config,
	// so a -config after the command is dropped rather than refused. The rule it
	// protects is TestVersionIgnoresAConfigFile's: a broken config file must not
	// be able to stop a bug report.
	if name == "version" {
		return cmd.run(options.DropConfigFlag(rest[1:]), stdout, stderr)
	}
	argv := append(rootArgs, rest[1:]...)
	// The stdin-reading commands own the process's stdin; every other one has
	// no reader to give and is dispatched through run.
	if cmd.runWithStdin != nil {
		return cmd.runWithStdin(argv, stdin, stdout, stderr)
	}
	return cmd.run(argv, stdout, stderr)
}
