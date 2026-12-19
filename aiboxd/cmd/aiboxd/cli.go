package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"aiboxd/internal/adapters/httpapi"
	"aiboxd/internal/assetscmd"
	"aiboxd/internal/cliui"
	"aiboxd/internal/domain"
	"aiboxd/internal/host"
)

// This file is the command surface: `aiboxd [-config <path>] <command> [flags]`.
//
// It exists because the binary used to be a flat flag pile. Every flag was
// top-level, so there was nowhere to put a second thing to do; the operator
// daemonised it by hand with `setsid nohup`, stopped it with `pgrep`-and-kill, and
// had no way to ask "is it running" or "what did it decide at startup". Naming the
// work is what makes the service unit a two-line ExecStart and makes `status`
// expressible at all.
//
// THE EXIT CODES are `cmd/assets`', verbatim, because a caller has to tell the three
// apart without parsing English:
//
//	0  the command succeeded
//	1  the command ran and failed (a missing asset, a bad config, a refused bind)
//	2  USAGE: the command line itself was wrong (unknown command, unknown flag)
//
// A usage error is never 1: a retry policy that retries on 1 would loop forever on a
// typo, and a `systemd` Restart=on-failure would restart a command that did not
// exist.
const (
	exitOK    = 0
	exitFail  = 1
	exitUsage = 2
)

// command is one entry in the dispatch table.
type command struct {
	// summary is the one-line description in the COMMANDS section of
	// `aiboxd help`. It is a phrase, not a sentence: the manual page's column
	// is where terseness is enforced, not the registration.
	summary string
	// usage is what `<cmd> -h` prints. It is the command's OWN page, rendered by
	// the same manual-page renderer as the root's, and it never repeats a flag
	// the command does not take.
	usage func() string
	// run is the command body. It returns the process exit code; errors are
	// printed by the caller as "FAILED: %v" so every failure has one shape.
	run func(args []string, stdout, stderr io.Writer) int
	// runWithStdin is the body of a command that READS this process's stdin, for
	// the same reason the fs and stdin verbs take the reader as a parameter: a
	// test cannot hand the process a second stdin, so a body that reached for
	// os.Stdin would be provable only by piping into a subprocess. When it is set
	// the dispatcher prefers it over run, and run stays nil.
	runWithStdin func(args []string, stdin io.Reader, stdout, stderr io.Writer) int
	// group is set for a command that dispatches verbs of its own. Its `<cmd> -h`
	// is NOT answered here: `sandbox create -h` asks about create, and only the
	// group can tell create from the group page. A flat command leaves this
	// false and gets the generic handling at cli.go's help loop.
	group bool
}

// rootUsageLine and rootSummary are the root page's USAGE and DESCRIPTION.
const (
	rootUsageLine = "  aiboxd [OPTIONS] COMMAND [ARGS]"
	rootSummary   = "Firecracker/Kata sandbox daemon serving the Vercel Sandbox API."
)

// commands is the dispatch table. It is data rather than a switch so the usage text
// and the help subcommand's existence can be ASSERTED against it: a command
// documented but not dispatched, or dispatched but undocumented, fails a test.
var commands = map[string]command{
	"run": {
		summary: "run the daemon in the foreground",
		usage:   runUsage,
		run:     runCmd(runForeground),
	},
	"status": {
		summary: "report daemon state; exit 0 when healthy",
		usage:   statusUsage,
		run:     statusCmd,
	},
	"version": {
		summary: "print version, toolchain and pinned assets",
		usage:   versionUsage,
		run:     versionCmd,
	},
	"create": {
		summary: "create a sandbox on the running daemon",
		usage:   func() string { return daemonVerbUsage("create") },
		run:     createCmd,
	},
	"list": {
		summary: "list the running daemon's sandboxes",
		usage:   func() string { return daemonVerbUsage("list") },
		run:     listCmd,
	},
	"get": {
		summary: "show one sandbox on the running daemon",
		usage:   func() string { return daemonVerbUsage("get") },
		run:     getCmd,
	},
	"exec": {
		summary: "run a command in a sandbox on the running daemon",
		usage:   func() string { return daemonVerbUsage("exec") },
		run:     execCmd,
	},
	"stop": {
		summary: "stop a sandbox's session on the running daemon",
		usage:   func() string { return daemonVerbUsage("stop") },
		run:     stopCmd,
	},
	"start": {
		summary: "resume a stopped sandbox on the running daemon",
		usage:   func() string { return daemonVerbUsage("start") },
		run:     startCmd,
	},
	"stdin": {
		summary:      "stream stdin into a command on the running daemon",
		usage:        func() string { return daemonVerbUsage("stdin") },
		runWithStdin: stdinStreamCmd,
	},
	"logs": {
		summary: "print a command's logs from the running daemon",
		usage:   func() string { return daemonVerbUsage("logs") },
		run:     logsStreamCmd,
	},
	"fs": {
		summary:      "read and write files on the running daemon",
		usage:        fsGroupUsage,
		runWithStdin: fsCmdWithStdin,
		group:        true,
	},
	"config": {
		summary: "validate a config file and print its parsed values",
		usage:   configUsage,
		run:     configCmd,
	},
	"sandbox": {
		summary: "drive sandboxes in process, without a daemon",
		usage:   sandboxGroupUsage,
		run:     sandboxCmd,
		group:   true,
	},
	"assets": {
		summary: "provision the VM assets -backend=real needs",
		usage:   assetscmd.AssetsGroupUsage,
		run:     assetsCmd,
		group:   true,
	},
	"sdk": {
		summary: "report on the pinned @vercel/sandbox dependency",
		usage:   sdkGroupUsage,
		run:     sdkCmd,
		group:   true,
	},
	"install": {
		summary: "install the binary, unit, config example and assets",
		usage:   installUsage,
		run:     installCmd,
	},
	"uninstall": {
		summary: "remove exactly what install wrote",
		usage:   uninstallUsage,
		run:     uninstallCmd,
	},
}

// assetsCmd is the `assets` group's entry in the dispatch table. The work lives in
// internal/assetscmd; this is the three lines that name it, so `aiboxd assets` is a
// group OF THIS BINARY rather than a second binary's argv.
func assetsCmd(args []string, stdout, stderr io.Writer) int {
	return assetscmd.Assets(args, stdout, stderr)
}

// assetsGroupUsage is `aiboxd assets -h` and `aiboxd help assets`. The page is
// rendered by the package that owns the table, so the page and the dispatch cannot
// disagree about which verbs exist.
func assetsGroupUsage() string {
	return assetscmd.AssetsGroupUsage()
}

// cliMain is the whole binary. It is a function taking its streams so a test can
// run it in-process and read what an operator would see; `main` is the three lines
// that call it with the real ones.
//
// STDIN is the real one here. The commands that read it (`stdin`, `fs write
// -source -`) take the reader as a parameter, and this is the single place the
// process's own is threaded in, so a test hands its own reader to
// cliMainWithStdin instead and nothing reads the test binary's stdin.
func cliMain(args []string, stdout, stderr io.Writer) int {
	return cliMainWithStdin(args, os.Stdin, stdout, stderr)
}

// cliMainWithStdin is cliMain with the reader the stdin-reading commands consume.
func cliMainWithStdin(args []string, stdin io.Reader, stdout, stderr io.Writer) int { // `-h`, `--help` and `-help` before anything is a request for the top-level
	// help. They are answered here, before the root flags are split, because
	// splitRootArgs would treat them as root flags.
	if len(args) > 0 {
		switch args[0] {
		case "-h", "--help", "-help":
			if len(args) > 1 {
				// A GROUP answers its own -h. `aiboxd -h sandbox` must reach
				// sandboxDispatch, which parses the rest of the line and can tell
				// `sandbox -h create` (the verb's page) from `sandbox -h` (the
				// group's). Printing the group page here would answer for it with
				// arguments still unread, which is the policy violation the group's
				// -h exists to prevent.
				cmd, ok := commands[args[1]]
				if !ok {
					return usageError(stderr, args[1], "no such command")
				}
				if cmd.group {
					return cliMainWithStdin(append([]string{args[1]}, args[2:]...), stdin, stdout, stderr)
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
	rootArgs, rest := splitRootArgs(args)

	// No command at all is a usage error: it used to run the demo, and that now
	// has a name.
	if len(rest) == 0 {
		return usageError(stderr, "", "")
	}
	if rest[0] == "help" {
		if len(rest) > 1 {
			if rest[1] == "-h" || rest[1] == "--help" || rest[1] == "-help" {
				fmt.Fprint(stdout, helpUsage())
				return exitOK
			}
			if cmd, ok := commands[rest[1]]; ok {
				fmt.Fprint(stdout, cmd.usage())
				return exitOK
			}
			return usageError(stderr, rest[1], "no such command")
		}
		fmt.Fprint(stdout, usageText())
		return exitOK
	}

	name := rest[0]
	cmd, ok := commands[name]
	if !ok {
		return usageError(stderr, name, "")
	}

	// `<cmd> -h` is a request, so it goes to stdout and exits 0. Everything else
	// is the command's own business. It is handled for EVERY FLAT command,
	// including the ones that take no flags of their own.
	//
	// A GROUP is excluded: `sandbox create -h` asks about the create verb, and
	// this loop cannot tell that from a request for the group page. The group's
	// own dispatch answers it, which is the only place with the verb.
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
	// be able to stop a bug report. Dropping it (instead of erroring) is the
	// gentler reading of the same rule — the operator asked for the version and
	// gets it — and it stays honest because nothing reads the path.
	if name == "version" {
		return cmd.run(dropConfigFlag(rest[1:]), stdout, stderr)
	}
	argv := append(rootArgs, rest[1:]...)
	// The stdin-reading commands own the process's stdin; every other one has
	// no reader to give and is dispatched through run.
	if cmd.runWithStdin != nil {
		return cmd.runWithStdin(argv, stdin, stdout, stderr)
	}
	return cmd.run(argv, stdout, stderr)
}

// dropConfigFlag removes every -config <path> / -config=<path> from args.
//
// It exists for `version` alone, which must not read a config file and must not
// fail because one was passed after the command name. It is a REMOVAL and not a
// parse so a value that looks like a flag (`-config -weird`) cannot be mistaken
// for one.
func dropConfigFlag(args []string) []string {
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
func splitRootConfig(args []string) (root, rest []string) {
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
type sandboxVerbFlags struct {
	create *sandboxCreateOptions
	json   bool
	help   bool
}

// The rule is positional and deliberately simple: a root flag is one that appears
// BEFORE the first non-flag token. That is the shape the usage text documents
// (`aiboxd -config /etc/... run`), and refusing anything else is a usage error
// rather than a guess — `aiboxd run -config x` would otherwise silently look for
// a config file at a path the operator did not intend.
func splitRootArgs(args []string) (root, rest []string) {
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

// usageError prints the usage text and a one-line reason, and returns exitUsage.
//
// `what` is the offending token, quoted so a typo is visible. It is printed on
// STDERR because it was not asked for: stdout is for output a pipe would want.
func usageError(stderr io.Writer, what, why string) int {
	if what != "" {
		if why != "" {
			fmt.Fprintf(stderr, "aiboxd: %s: %s\n\n", what, why)
		} else {
			fmt.Fprintf(stderr, "aiboxd: no such command %q\n\n", what)
		}
	}
	fmt.Fprint(stderr, usageText())
	return exitUsage
}

// usageText is the top-level manual page, rendered from the dispatch table and
// the flag sets the binary actually parses, so none of them can drift from it.
func usageText() string {
	return renderRootHelp(rootFlagSet(), runFlagSet())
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

// newRootFlagSet is the ROOT's own flag set: -config and nothing else. It is the
// set splitRootArgs consumes, and the one the root page's OPTIONS describes.
func rootFlagSet() *flag.FlagSet {
	fs := newFlagSet()
	fs.String(configFlag, "", "TOML settings file; precedes the command")
	return fs
}

// runUsage is `run -h`: the command's own page, with `run`'s flags and no other.
func runUsage() string {
	return commandPage("run",
		"Run the daemon in the foreground; it does not fork or detach.",
		runFlagSet(), nil, []section{realBackendSection(), dnsSection()})
}

// helpUsage is `help -h`: how to ask for help, and nothing else.
func helpUsage() string {
	return manualPage(
		section{Header: "USAGE", Lines: []string{"  aiboxd help [COMMAND]"}},
		section{Header: "DESCRIPTION", Lines: cliui.WrapParagraph(
			"Print the top-level manual page, or COMMAND's own page.")},
		section{Header: "EXAMPLES", Lines: []string{
			"  aiboxd help",
			"  aiboxd help run",
		}},
		section{Header: "SEE ALSO", Lines: []string{"  aiboxd(8)"}},
	)
}

// hasBannedProse reports whether text contains the emphasis style that does not
// belong on a man page: prose emphasis by capitals, or a dash used as punctuation.
func hasBannedProse(text string) bool {
	for _, banned := range []string{"DELIBERATELY", "REQUIRED", "MANDATORY"} {
		if strings.Contains(text, banned) {
			return true
		}
	}
	return strings.ContainsAny(text, "\u2014\u2013")
}

// descriptionBudget is how many characters of a flag's description fit before the
// OPTIONS column, and therefore the point past which a description is prose
// rather than a phrase.
const descriptionBudget = 60

// checkDescription reports what is wrong with a flag's one-line description, or
// "" when it is still a phrase. It lives beside the renderer so the budget and the
// banned patterns have one definition, and the tests assert through it.
func checkDescription(name, desc string) string {
	if hasBannedProse(desc) || strings.Contains(desc, ". ") || strings.HasSuffix(desc, ".") {
		return "flag -" + name + " describes more than one clause: " + desc
	}
	if n := len(desc); n > descriptionBudget {
		return "flag -" + name + " description is " + strconv.Itoa(n) +
			" characters, budget " + strconv.Itoa(descriptionBudget) + ": " + desc
	}
	return ""
}

// newFlagSet is an empty parse target with its own output, used for help rendering
// and by tests that need a set to register into. It registers NOTHING: every caller
// adds what it needs through registerFlags, so the flags a test parses are the
// flags `run` parses.
func newFlagSet() *flag.FlagSet {
	fs := flag.NewFlagSet("aiboxd", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// runCmd adapts a daemon body to the dispatch table's signature, adding the one
// thing every daemon command does identically: turn a configuration error into
// `FAILED: <err>` and exit with the code its KIND calls for.
func runCmd(body func(*options, rootConfig, io.Writer) error) func([]string, io.Writer, io.Writer) int {
	return func(args []string, stdout, stderr io.Writer) int {
		rootArgs, cmdArgs := splitRootArgs(args)
		opts, root, err := resolveConfig(rootArgs, cmdArgs, nil)
		if err != nil {
			return exitFor(stderr, err)
		}
		if err := body(opts, root, stderr); err != nil {
			return exitFor(stderr, err)
		}
		return exitOK
	}
}

// exitFor prints err and returns the exit code its kind calls for: 2 when the
// COMMAND LINE was wrong (an unknown flag, a stray argument), 1 when the command
// ran and failed (a missing asset, a refused bind).
//
// The distinction is decided once, here, from the error's identity, so no command
// can return 2 for a failure or 1 for a typo by accident.
func exitFor(stderr io.Writer, err error) int {
	if errors.Is(err, errUsage) {
		fmt.Fprintf(stderr, "aiboxd: %v\n", err)
		return exitUsage
	}
	fmt.Fprintf(stderr, "FAILED: %v\n", err)
	return exitFail
}

// fail is the one OPERATIONAL failure format: "FAILED: <err>" on stderr, exit 1.
// It matches cmd/assets and the pre-split binary, so an operator's grep for
// FAILED: still works and a log parser sees one shape.
func fail(stderr io.Writer, err error) int {
	fmt.Fprintf(stderr, "FAILED: %v\n", err)
	return exitFail
}

// errUsage marks an error that is the COMMAND LINE's fault, so the dispatcher can
// answer with exit 2 rather than 1. It wraps the underlying message so the flag
// parser's own wording survives.
var errUsage = errors.New("usage")

// usageErr wraps err so exitFor reports it as a usage failure.
func usageErr(err error) error { return fmt.Errorf("%w: %v", errUsage, err) }

// --- run ----------------------------------------------------------------------

// runForeground is `run`: the daemon, in the foreground, until a signal.
func runForeground(opts *options, root rootConfig, stderr io.Writer) error {
	return daemonMain(opts, root, stderr)
}

// daemonMain is the ONE startup path.
//
// `serve` was removed rather than shipped: it was documented as "exit 0 once the
// listener is bound", and nothing implemented that — the flag was ignored, so it
// behaved as `run` and its help page lied. `make conformance` polls the port
// instead, which is one loop with an obvious meaning and no second startup path.
//
// The order is load-bearing and unchanged from the pre-split binary: validate the
// backend, prove the assets, resolve the token, resolve the uid pair, resolve the
// resolvers, load the image map — ALL before anything is constructed or a socket
// exists. A refusal therefore cannot leave a half-wired daemon or a bound port
// behind, and a missing -kernel fails naming the flag rather than at the first boot
// inside the jailer, where the path is chroot-relative.
func daemonMain(opts *options, root rootConfig, stderr io.Writer) error {
	if err := opts.validate(); err != nil {
		return err
	}
	if opts.backend == backendReal {
		if err := opts.realAssets(); err != nil {
			return err
		}
		// -netns-dir is NOT an asset (see realAssets): it is created here, at the
		// same startup gate, when it is absent and this process may create it,
		// and refused with the remedy named when it may not. Doing it here rather
		// than in the network adapter keeps a creatable host prerequisite out of
		// a constructor whose contract is that it probes nothing.
		if err := ensureNetNSDir(opts.netNSDir, os.Mkdir); err != nil {
			return err
		}
		// THE HOST PREFLIGHT. Real backend only: the fake doubles need nothing from
		// the machine. An uncapped daemon (capacity 0) reads nothing and refuses
		// nothing, which is why the change is inert until -max-sandboxes is set.
		//
		// The hard descriptor limit is read ONCE here and used for both decisions
		// below: the preflight's requirement and the jailer's derived budget. Two
		// reads could observe different limits and the two answers would disagree.
		hard, err := host.NoFileHardLimit()
		if err != nil {
			return fmt.Errorf("read RLIMIT_NOFILE: %w", err)
		}
		capacity, err := opts.capacityOf()
		if err != nil {
			return err
		}
		if capacity.Configured() {
			if err := checkJailerNoFile(
				jailerNoFile(uint64(opts.vmmNoFile), uint64(opts.vmmNoFileCeiling), hard),
				hard, "-vmm-no-file", "-vmm-no-file-ceiling"); err != nil {
				return err
			}
		}
		advisories, err := startupPreflight(opts.backend, uint64(capacity), uint64(opts.memMiB),
			host.Host{
				NoFileHard:          func() (uint64, error) { return hard, nil },
				MemAvailableMiB:     host.MemAvailableMiB,
				NeighbourThresholds: host.System().NeighbourThresholds,
			})
		if err != nil {
			return err
		}
		for _, a := range advisories {
			fmt.Fprintf(stderr, "aiboxd: advisory: %s\n", a.Message)
		}
	}

	policy, err := opts.resolveGIDPolicy()
	if err != nil {
		return err
	}

	// The token is resolved only when the API is served: `run` with no -http is
	// the CLI demo, binds no socket, and has nothing to authenticate — and
	// generating a credential for it would mint a secret no listener uses.
	//
	// With no token from flag, environment or config file, startupToken CREATES
	// one (tokenfile.go) and the startup line below names the FILE. The value is
	// never printed by any command.
	var authToken, authLine string
	if opts.httpAddr.value != "" {
		token, src, err := opts.resolveStartupToken()
		if err != nil {
			return err
		}
		authToken = token
		authLine = opts.authSummary(token, src)
	}

	ids := opts.newVMIDs()

	dns, err := opts.dnsServerList(resolvConfPathVar)
	if err != nil {
		return err
	}

	images, err := httpapi.LoadImageMap(opts.imageMap)
	if err != nil {
		return err
	}

	// The startup report's sink: the configured [log] file if there is one,
	// otherwise the inherited stderr. This is the whole of what a deployment gets
	// instead of `>log 2>&1`, and it is why the unit file needs no shell.
	logw, closeLog, err := openLog(root.logFile, stderr)
	if err != nil {
		return err
	}
	defer closeLog()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return runDaemon(ctx, daemonRun{
		image:     opts.image,
		memMiB:    opts.memMiB,
		vcpus:     opts.vcpus,
		execLine:  opts.execLin,
		policy:    policy,
		httpAddr:  opts.httpAddr.value,
		images:    images,
		opts:      opts,
		ids:       ids,
		authToken: authToken,
		authLine:  authLine,
		dns:       dns,
		logw:      logw,
	})
}

// daemonRun is the resolved, validated bundle `runDaemon` needs. A struct rather
// than eleven positional parameters: two of the parameters were adjacent strings
// (chrootBase, authToken) and a transposition there would have been a compile-clean
// disaster.
type daemonRun struct {
	image    string
	execLine string
	memMiB   int
	vcpus    int
	policy   domain.UserGroupPolicy
	httpAddr string
	images   httpapi.ImageMapSource
	opts     *options
	ids      vmmIDs
	// authToken is the credential itself; authLine is what the startup report
	// says ABOUT it (its source, never its value). They are separate fields
	// because the one that is safe to log is a different thing from the one that
	// authenticates, and an accidental swap must not be spelled the same way.
	authToken string
	authLine  string
	dns       []string
	logw      io.Writer
}

// authField is the auth part of the startup line, falling back to the bare
// "on" marker when no token was resolved (the CLI demo path, which serves no
// API).
func (d daemonRun) authField() string {
	if d.authLine != "" {
		return d.authLine
	}
	return authEnabledSummary
}
