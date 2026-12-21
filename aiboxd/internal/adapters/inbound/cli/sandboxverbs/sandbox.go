package sandboxverbs

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"fmt"
	"io"
	"os"
	"slices"

	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/help"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/invoke"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/verbs"
	"aiboxd/internal/adapters/inbound/cli/ui"
)

// This file is `aiboxd sandbox-dev`: a command GROUP that drives workloads in
// process, through the domain use cases.
//
// WHY A GROUP AND NOT A CLIENT. internal/adapters/inbound/daemon is one adapter over the
// application seam; this is a second one, and a third party's SDK is a client of
// the first. A CLI that spoke HTTP to our own daemon would be testing the wire
// layer against itself, would need a listener, a token and a running process, and
// would prove nothing about the use cases. These verbs call the SAME constructors
// the HTTP adapter does — sandbox.NewCreateSandbox, cmdp.NewExecProcess,
// sandbox.NewStopSandbox — so there is one behaviour and two ways in.
//
// THE PROCESS BOUNDARY, stated plainly rather than hidden: sandbox.Repo is the
// in-process catalogue and nothing persists it. A second `aiboxd sandbox-dev`
// invocation therefore starts with an EMPTY repo and cannot see a sandbox an
// earlier invocation created. That is a property of the application seam, and
// `list` says so on an empty repo instead of printing a bare header that reads as
// "nothing exists".
//
// THE BACKEND, AND WHY -backend=real IS REFUSED. -backend=fake is the default
// here for the same reason it is in the daemon, and both are wired by the same
// switch (backend.Open in backend/facade.go:17). -backend=real is REFUSED for every verb that
// boots, execs into or otherwise reaches a machine, and refused BEFORE a backend
// is wired, because in this group it would leak:
//
//   - the Firecracker jailer is started with Setsid (firecracker/boot/launch/launch.go:80), so the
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
// deps.RealBackendRefusal is the one refusal, and deps.NeedsRealBackend is the
// one classification.
//
// WHAT THIS MEANS FOR THE EMULATED BACKEND: the process boundary above is a
// property of the application seam, not of the backend, so a fake sandbox is
// still held for exactly one invocation. `list` says so on an empty repo instead
// of printing a bare header that reads as "nothing exists".

// sandboxVerb is one entry in the group's command table.
type sandboxVerb struct {
	// run is the verb's body. It returns the process exit code so a verb that
	// must reflect a guest status (exec) can; any other code is options.ExitOK/options.ExitFail.
	run func(ctx context.Context, inv *invoke.Invocation) (int, error)
}

// sandboxVerbs is the group's dispatch table.
//
// It is DATA rather than a switch, for the same reason the root's `commands` is:
// the usage text is rendered FROM it, so a verb that is documented but not
// dispatched, or dispatched but undocumented, fails a test derived from this map.
// `cp` and any filesystem verb are deliberately absent: the domain has no use
// case for them, and inventing one here would put application behaviour in a
// command adapter.
var sandboxVerbs = map[string]sandboxVerb{
	"create": {},
	"list":   {},
	"get":    {},
	"exec":   {},
	"stop":   {},
	"help":   {},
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
	for name, run := range map[string]func(context.Context, *invoke.Invocation) (int, error){
		"create": verbs.RunCreate,
		"list":   verbs.RunList,
		"get":    verbs.RunGet,
		"exec":   verbs.RunExec,
		"stop":   verbs.RunStop,
		"help":   verbs.RunHelp,
	} {
		v := sandboxVerbs[name]
		v.run = run
		sandboxVerbs[name] = v
	}
}

// VerbNames lists the table's keys in render order. Test seam: only the
// sandboxverbs tests call it.
func VerbNames() []string {
	names := make([]string, 0, len(sandboxVerbs))
	for _, name := range help.VerbOrder {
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

// Run is the group's entry in the root's dispatch table.
func Run(args []string, stdout, stderr io.Writer) int {
	return sandboxDispatch(args, stdout, stderr)
}

// THE HELP POLICY, in one place because it is one rule:
//
//   - help WINS over the sibling flags: `sandbox-dev stop -h -dns=X` prints the page
//     and exits 0 even when X is bad, and `sandbox-dev -h` prints the group's page.
//   - but only AFTER the flags that were written alongside it have been PARSED
//     and, where this command checks them, VALIDATED. A page printed for a
//     command line that does not parse teaches that a typo is harmless; it is
//     not, and the operator finds out on the run that matters.
//   - the GROUP'S `-h` is answered BY THE GROUP. cli.go's root shortcut fires
//     only for a flat command, so `aiboxd -h sandbox-dev` reaches this function with
//     the group's own argv instead of having the page printed over it.
//
// The consequence for what runs alongside -h: the configuration chain is applied
// in full (so a bad -backend or an unreadable config file is refused), but no
// backend is WIRED and no nameserver is derived, because the invocation ends in a
// page.
//
// sandboxDispatch is `aiboxd [GLOBAL OPTIONS] sandbox-dev [GLOBAL OPTIONS] VERB [ARGS]`.
//
// The verb is the first non-flag token. The group's flags may appear before or
// after it; the verb's own flags and argv follow it. A bare `sandbox-dev`, and
// `sandbox-dev help`, print the group's page.
func sandboxDispatch(args []string, stdout, stderr io.Writer) int {
	verb, before, after := help.SplitArgs(args)

	// No verb: the group page, after the flags written before it have been read
	// and checked. `help` is the same request with a name.
	if verb == "" || verb == "help" {
		return help.HelpPage(verb, before, after, stdout, stderr)
	}
	v, ok := sandboxVerbs[verb]
	if !ok {
		fmt.Fprintf(stderr, "aiboxd: no such sandbox verb %q\n\n", verb)
		fmt.Fprint(stderr, help.GroupUsage())
		return options.ExitUsage
	}

	inv, err := invoke.New(verb, before, after)
	if err != nil {
		return options.ExitFor(stderr, err)
	}
	inv.Stdout, inv.Stderr = stdout, stderr
	// THE PAINTER IS BUILT ONCE, HERE, for the invocation's own stdout: a verb
	// handed the invocation renders through the policy this decided, and no verb
	// constructs a second one (which is how one path ends up colouring a pipe).
	inv.Painter = painterForStdout(stdout)
	if inv.Help {
		fmt.Fprint(stdout, help.VerbUsage(verb))
		return options.ExitOK
	}

	code, err := v.run(context.Background(), inv)
	if err != nil {
		return options.ExitFor(stderr, err)
	}
	return code
}

// sandboxPainterEnv and sandboxPainterNoColor are the two environment probes
// ui.PainterFor takes as functions, so a test can decide them.
//
// They are variables for the same reason deps.GroupDeps is: the policy is
// ui's, and this is the binary's statement of `os.Getenv` / NO_COLOR's
// presence. In production neither is replaced.
var (
	sandboxPainterEnv     = os.Getenv
	sandboxPainterNoColor = func(name string) bool { _, ok := os.LookupEnv(name); return ok }
	sandboxPainterIsTTY   = func(w io.Writer) bool {
		f, ok := w.(*os.File)
		return ok && ui.IsTerminal(f.Fd())
	}
)

// painterForStdout decides the colour policy for a command's stdout.
//
// ui.PainterFor requires the writer to BE os.Stdout for colour to be on at all,
// so a test's bytes.Buffer, a pipe and a redirected file are all plain text with no
// further probe. That is why a test asserts content and not escape codes.
func painterForStdout(w io.Writer) ui.Painter {
	return ui.PainterFor(w, sandboxPainterEnv, sandboxPainterNoColor, sandboxPainterIsTTY)
}

// PainterForStdout is painterForStdout, exported: the daemon's create verb paints
// the same way, and a second definition of "when is colour on" is a second answer.
func PainterForStdout(w io.Writer) ui.Painter { return painterForStdout(w) }
