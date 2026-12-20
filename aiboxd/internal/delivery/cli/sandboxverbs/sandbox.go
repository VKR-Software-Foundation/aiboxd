package sandboxverbs

import (
	"aiboxd/internal/delivery/cli/options"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"aiboxd/internal/delivery/cli/ui"
)

// This file is `aiboxd sandbox`: a command GROUP that drives workloads in
// process, through internal/app.
//
// WHY A GROUP AND NOT A CLIENT. internal/delivery/daemon is one adapter over the
// application seam; this is a second one, and a third party's SDK is a client of
// the first. A CLI that spoke HTTP to our own daemon would be testing the wire
// layer against itself, would need a listener, a token and a running process, and
// would prove nothing about the use cases. These verbs call the SAME constructors
// the HTTP adapter does — sandbox.NewCreateSandbox, cmdp.NewExecProcess,
// sandbox.NewStopSandbox — so there is one behaviour and two ways in.
//
// THE PROCESS BOUNDARY, stated plainly rather than hidden: sandbox.Repo is the
// in-process catalogue and nothing persists it. A second `aiboxd sandbox`
// invocation therefore starts with an EMPTY repo and cannot see a sandbox an
// earlier invocation created. That is a property of the application seam, and
// `list` says so on an empty repo instead of printing a bare header that reads as
// "nothing exists".
//
// THE BACKEND, AND WHY -backend=real IS REFUSED. -backend=fake is the default
// here for the same reason it is in the daemon, and both are wired by the same
// switch (openBackend in main.go). -backend=real is REFUSED for every verb that
// boots, execs into or otherwise reaches a machine, and refused BEFORE a backend
// is wired, because in this group it would leak:
//
//   - the Firecracker jailer is started with Setsid (firecracker/boot.go), so the
//     VMM, its TAP, its netns and its NAT rule survive the CLI process exiting;
//   - sandbox.Repo is process-local and nothing persists it, so the next invocation
//     starts with an EMPTY repo and `sandbox stop` cannot see the sandbox the
//     previous one left running.
//
// "Nothing a verb creates outlives the process that created it" states the
// invariant the verbs are designed around. A real backend would break it, so the
// verbs that reach a machine (create, exec, stop) refuse, and the refusal names
// the daemon-backed alternative. The verbs that read the in-process repo (list,
// get) and the page verb (help) wire nothing and are unaffected.
// sandboxRealBackendRefusal is the one refusal, and verbNeedsRealBackend is the
// one classification.
//
// WHAT THIS MEANS FOR THE EMULATED BACKEND: the process boundary above is a
// property of the application seam, not of the backend, so a fake sandbox is
// still held for exactly one invocation. `list` says so on an empty repo instead
// of printing a bare header that reads as "nothing exists".

// sandboxVerb is one entry in the group's command table.
type sandboxVerb struct {
	// summary is the one-line description in the group page's COMMANDS block.
	summary string
	// description is the sentence the verb's own NAME line carries.
	description string
	// operand is the SYNOPSIS operand ("NAME", "VERB"), or "" for a verb that
	// takes none.
	operand string
	// run is the verb's body. It returns the process exit code so a verb that
	// must reflect a guest status (exec) can; any other code is options.ExitOK/options.ExitFail.
	run func(ctx context.Context, inv *sandboxInvocation) (int, error)
	// examples is `<verb> -h`'s EXAMPLES block.
	examples []string
	// flags registers this verb's OWN flags on fs, if it has any. The group's
	// flags are already there; a verb must never register one of those.
	flags func(fs *flag.FlagSet, o *options.SandboxCreateOptions)
	// json reports whether the verb accepts -json.
	json bool
	// exitStatus is the verb's own EXIT STATUS block when the family's 0/1/2
	// cannot describe it. Empty means the page prints cliui.ExitStatusLines().
	exitStatus []string
}

// sandboxVerbs is the group's dispatch table.
//
// It is DATA rather than a switch, for the same reason the root's `commands` is:
// the usage text is rendered FROM it, so a verb that is documented but not
// dispatched, or dispatched but undocumented, fails a test derived from this map.
// `cp` and any filesystem verb are deliberately absent: internal/app has no use
// case for them, and inventing one here would put application behaviour in a
// command adapter.
//
// THE EXAMPLES ARE SINGLE INVOCATIONS. Nothing a verb creates outlives the
// process that created it, so an example like `exec NAME -- CMD` would teach a
// workflow that cannot run: there is no invocation in which NAME exists. Each
// example is therefore one invocation that works on its own.
var sandboxVerbs = map[string]sandboxVerb{
	"create": {
		summary:     "create a sandbox from an image",
		description: "Create one sandbox with -backend=fake, print it, and hold it for this process. -backend=real is refused: start the daemon and use `aiboxd create`.",
		examples: []string{
			"  aiboxd sandbox create -image alpine:3.20 -dns 192.0.2.53",
			"  aiboxd sandbox create -image alpine:3.20 -memory 512 -vcpus 2 -json",
		},
		flags: registerSandboxCreateFlags,
		json:  true,
	},
	"list": {
		summary:     "list the sandboxes this process holds",
		description: "List every sandbox held by this process, one row each.",
		examples: []string{
			"  aiboxd sandbox list",
			"  aiboxd sandbox list -q",
			"  aiboxd sandbox list -json",
		},
		flags: registerSandboxQuietFlag,
		json:  true,
	},
	"get": {
		summary:     "show one sandbox",
		description: "Show one sandbox by name.",
		operand:     "NAME",
		examples: []string{
			"  aiboxd sandbox get NAME",
			"  aiboxd sandbox get NAME -q",
			"  aiboxd sandbox get NAME -json",
		},
		flags: registerSandboxQuietFlag,
		json:  true,
	},
	"exec": {
		summary: "run a command in a sandbox and wait for it",
		// THE DESCRIPTION MUST NOT OVERCLAIM. Output is forwarded per chunk as its
		// channel delivers it, and each stream keeps its own order; the two
		// channels are independent, so chunks that are ready at the same instant
		// are written in whichever order the select picks. "Interleaved" would
		// promise a single ordered stream the port does not have.
		description: "Run one command in a ready sandbox, forwarding its output as it " +
			"arrives (each stream in order), and wait. -backend=real is refused: start " +
			"the daemon and use `aiboxd exec`.",
		operand: "NAME -- CMD [ARG...]",
		examples: []string{
			"  aiboxd sandbox create -dns 192.0.2.53",
			"  aiboxd sandbox exec sb-1 -- /bin/sh -c id",
			"  aiboxd sandbox exec sb-1 -- /bin/ls /",
		},
		exitStatus: sandboxExecExitStatus,
	},
	"stop": {
		summary: "stop a sandbox; stopping twice is not an error",
		description: "Stop one sandbox and release its machine; a second stop is a no-op. " +
			"-backend=real is refused: start the daemon and use `aiboxd stop`.",
		operand: "NAME",
		examples: []string{
			"  aiboxd sandbox stop NAME",
			"  aiboxd sandbox stop NAME -json",
		},
		json: true,
	},
	"help": {
		summary:     "print this page, or one verb's page",
		description: "Print the group's page, or VERB's own page.",
		operand:     "[VERB]",
		examples: []string{
			"  aiboxd sandbox help",
			"  aiboxd sandbox help exec",
		},
	},
}

// init binds each verb's body.
//
// The literals above are DATA only, and this is what lets them be: every verb's
// body reaches sandboxVerbs (help renders a page from it, everything else
// resolves the configuration the same page describes), and a function value
// carried INSIDE the literal that reads the literal is an initialization cycle Go
// rejects. Assigning the bodies afterwards keeps the literal's initialization free
// of every reference to it.
func init() {
	for name, run := range map[string]func(context.Context, *sandboxInvocation) (int, error){
		"create": runSandboxCreate,
		"list":   runSandboxList,
		"get":    runSandboxGet,
		"exec":   runSandboxExec,
		"stop":   runSandboxStop,
		"help":   runSandboxHelp,
	} {
		v := sandboxVerbs[name]
		v.run = run
		sandboxVerbs[name] = v
	}
}

// sandboxVerbOrder is the order the group page lists the verbs in: the lifecycle
// as an operator meets it, then help.
//
// It is the RENDER order only. Dispatch is a map lookup, so a verb added to
// sandboxVerbs is reachable without touching this list; a verb missing from it is
// listed after these, which TestEverySandboxVerbIsDispatchedAndDocumented still
// covers because it reads the map.
var sandboxVerbOrder = []string{"create", "list", "get", "exec", "stop", "help"}

// sandboxVerbNames lists the table's keys in render order.
func sandboxVerbNames() []string {
	names := make([]string, 0, len(sandboxVerbs))
	for _, name := range sandboxVerbOrder {
		if _, ok := sandboxVerbs[name]; ok {
			names = append(names, name)
		}
	}
	for name := range sandboxVerbs {
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// --- dispatch ----------------------------------------------------------------

// sandboxCmd is the group's entry in the root's dispatch table.
func Run(args []string, stdout, stderr io.Writer) int {
	return sandboxDispatch(args, stdout, stderr)
}

// THE HELP POLICY, in one place because it is one rule:
//
//   - help WINS over the sibling flags: `sandbox stop -h -dns=X` prints the page
//     and exits 0 even when X is bad, and `sandbox -h` prints the group's page.
//   - but only AFTER the flags that were written alongside it have been PARSED
//     and, where this command checks them, VALIDATED. A page printed for a
//     command line that does not parse teaches that a typo is harmless; it is
//     not, and the operator finds out on the run that matters.
//   - the GROUP'S `-h` is answered BY THE GROUP. cli.go's root shortcut fires
//     only for a flat command, so `aiboxd -h sandbox` reaches this function with
//     the group's own argv instead of having the page printed over it.
//
// The consequence for what runs alongside -h: the configuration chain is applied
// in full (so a bad -backend or an unreadable config file is refused), but no
// backend is WIRED and no nameserver is derived, because the invocation ends in a
// page.
//
// sandboxDispatch is `aiboxd [GLOBAL OPTIONS] sandbox [GLOBAL OPTIONS] VERB [ARGS]`.
//
// The verb is the first non-flag token. The group's flags may appear before or
// after it; the verb's own flags and argv follow it. A bare `sandbox`, and
// `sandbox help`, print the group's page.
func sandboxDispatch(args []string, stdout, stderr io.Writer) int {
	verb, before, after := splitSandboxArgs(args)

	// No verb: the group page, after the flags written before it have been read
	// and checked. `help` is the same request with a name.
	if verb == "" || verb == "help" {
		return sandboxHelpPage(verb, before, after, stdout, stderr)
	}
	v, ok := sandboxVerbs[verb]
	if !ok {
		fmt.Fprintf(stderr, "aiboxd: no such sandbox verb %q\n\n", verb)
		fmt.Fprint(stderr, GroupUsage())
		return options.ExitUsage
	}

	inv, err := newSandboxInvocation(verb, before, after)
	if err != nil {
		return options.ExitFor(stderr, err)
	}
	inv.stdout, inv.stderr = stdout, stderr
	// THE PAINTER IS BUILT ONCE, HERE, for the invocation's own stdout: a verb
	// handed the invocation renders through the policy this decided, and no verb
	// constructs a second one (which is how one path ends up colouring a pipe).
	inv.painter = painterForStdout(stdout)
	if inv.help {
		fmt.Fprint(stdout, sandboxVerbUsage(verb))
		return options.ExitOK
	}

	code, err := v.run(context.Background(), inv)
	if err != nil {
		return options.ExitFor(stderr, err)
	}
	return code
}

// sandboxPainterEnv and sandboxPainterNoColor are the two environment probes
// cliui.PainterFor takes as functions, so a test can decide them.
//
// They are variables for the same reason sandboxGroupDeps is: the policy is
// cliui's, and this is the binary's statement of `os.Getenv` / NO_COLOR's
// presence. In production neither is replaced.
var (
	sandboxPainterEnv     = os.Getenv
	sandboxPainterNoColor = func(name string) bool { _, ok := os.LookupEnv(name); return ok }
	sandboxPainterIsTTY   = func(w io.Writer) bool {
		f, ok := w.(*os.File)
		return ok && cliui.IsTerminal(f.Fd())
	}
)

// painterForStdout decides the colour policy for a command's stdout.
//
// cliui.PainterFor requires the writer to BE os.Stdout for colour to be on at all,
// so a test's bytes.Buffer, a pipe and a redirected file are all plain text with no
// further probe. That is why a test asserts content and not escape codes.
func painterForStdout(w io.Writer) cliui.Painter {
	return cliui.PainterFor(w, sandboxPainterEnv, sandboxPainterNoColor, sandboxPainterIsTTY)
}

// PainterForStdout is painterForStdout, exported: the daemon's create verb paints
// the same way, and a second definition of "when is colour on" is a second answer.
func PainterForStdout(w io.Writer) cliui.Painter { return painterForStdout(w) }
