package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"aiboxd/internal/app"
	"aiboxd/internal/cliui"
	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// This file is `aiboxd sandbox`: a command GROUP that drives workloads in
// process, through internal/app.
//
// WHY A GROUP AND NOT A CLIENT. internal/adapters/httpapi is one adapter over the
// application seam; this is a second one, and a third party's SDK is a client of
// the first. A CLI that spoke HTTP to our own daemon would be testing the wire
// layer against itself, would need a listener, a token and a running process, and
// would prove nothing about the use cases. These verbs call the SAME constructors
// the HTTP adapter does — app.NewCreateSandbox, app.NewExecProcess,
// app.NewStopSandbox — so there is one behaviour and two ways in.
//
// THE PROCESS BOUNDARY, stated plainly rather than hidden: app.Repo is the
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
//   - app.Repo is process-local and nothing persists it, so the next invocation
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
	// must reflect a guest status (exec) can; any other code is exitOK/exitFail.
	run func(ctx context.Context, inv *sandboxInvocation) (int, error)
	// examples is `<verb> -h`'s EXAMPLES block.
	examples []string
	// flags registers this verb's OWN flags on fs, if it has any. The group's
	// flags are already there; a verb must never register one of those.
	flags func(fs *flag.FlagSet, o *sandboxCreateOptions)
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

// --- flags -------------------------------------------------------------------

// sandboxCreateOptions is what `create`'s own flags parse into.
type sandboxCreateOptions struct {
	image  string
	memory int
	vcpus  int
	// quiet is -q, registered for list and get where the answer a script wants is
	// the id alone rather than the table. It lives on this struct because it is a
	// verb flag, and this is the one verb-flag value the chain parses into.
	quiet bool
}

// The guest a `create` launches when neither -image nor -vcpus is given are the
// same values as the daemon's single-sandbox path (registerDemoFlags), so
// `sandbox create` and `run` launch the same guest when neither is told
// otherwise. They are these constants rather than a second pair of literals.
const (
	defaultDemoImage = "alpine:3.20"
	defaultDemoVCPUs = 1
)

// registerSandboxCreateFlags binds create's flags.
//
// -memory is create's own name for run's -mem because a create spells the unit
// out (`-memory 512` reads as MiB; `-mem 512` needs the page). -image and -vcpus
// are the daemon's names, so an operator who knows one knows the other and a
// config file's `image` key means the same thing to both.
//
// ALL THREE ARE BOUND HERE, and the chain's registration skips them on this path
// (see newSandboxInvocation). That is what keeps the page honest: the set the page
// is rendered from and the set the values are read from are the same three names.
func registerSandboxCreateFlags(fs *flag.FlagSet, o *sandboxCreateOptions) {
	fs.StringVar(&o.image, "image", defaultDemoImage, "image reference to launch")
	fs.IntVar(&o.memory, "memory", domain.MinMemoryMiB, "guest memory in MiB")
	fs.IntVar(&o.vcpus, "vcpus", defaultDemoVCPUs, "guest vCPU count")
}

// validate rejects a value the operator typed but this command cannot honour.
//
// -memory and -vcpus are checked for POSITIVITY here rather than left to the
// domain, because the domain reads 0 as "use the default": `create -memory=0`
// then silently became a 256 MiB guest. A number that was typed is either used
// or refused.
func (c *sandboxCreateOptions) validate() error {
	if c.memory <= 0 {
		return usageErr(fmt.Errorf("-memory=%d: guest memory must be a positive number of MiB "+
			"(the minimum is %d)", c.memory, domain.MinMemoryMiB))
	}
	if c.vcpus <= 0 {
		return usageErr(fmt.Errorf("-vcpus=%d: the guest must have at least one vCPU", c.vcpus))
	}
	return nil
}

// jsonFlag is the machine-readable switch on list, get and create.
const jsonFlag = "json"

// sandboxQuietFlag is the ids-only switch on list and get. It is NOT status's
// quietFlag (-quiet, a different command's spelling of a different idea), so the two
// cannot be confused by a reader or by a future rename.
const sandboxQuietFlag = "q"

// registerSandboxQuietFlag binds -q for the verbs whose output a script reads.
//
// It is registered on the verb, not the group, for the same reason -json is: a
// group flag would parse for every verb, and `exec -q` would then accept a setting
// that changes nothing.
func registerSandboxQuietFlag(fs *flag.FlagSet, o *sandboxCreateOptions) {
	fs.BoolVar(&o.quiet, sandboxQuietFlag, false, "print only the id, one per line")
}

// verbOwnsCreateFlags reports whether verb registers create's resource flags
// (-image/-memory/-vcpus) rather than only a verb flag like -q.
//
// It is read from the TABLE, so a verb that gains or loses create's flags cannot
// make this stale: the same registration renders the page and decides here.
func verbOwnsCreateFlags(verb string) bool {
	probe := newFlagSet()
	v, ok := sandboxVerbs[verb]
	if !ok || v.flags == nil {
		return false
	}
	v.flags(probe, &sandboxCreateOptions{})
	return probe.Lookup("image") != nil
}

// sandboxGroupFlagSet is the page's and splitSandboxArgs' view of the group's
// own flags: exactly the settings a verb of this group acts on, and nothing that
// belongs to the daemon.
// IT IS NOT THE PARSE TARGET. Parsing happens in resolveConfigWith, on the set the
// configuration chain walks, so a flag can never be written into a set nobody
// reads. This set exists to RENDER the page and to answer "is this token a flag
// and does it take a value", which are questions about the registration rather
// than about a particular argv.
//
// -config IS NOT HERE. It is the ROOT's flag (rootFlagSet); resolveConfigWith is
// its only reader, and splitRootConfig moves it into the root's argv from
// whichever side of the group name it was written.
//
// The daemon-only flags are deliberately absent: -http, -auth-token and
// -image-map describe a served daemon, -exec/-mem describe run's single demo
// sandbox, and chroot/cache/netns are claimed only by the serving path. No verb
// here binds a socket or owns a jail, so registering them would document settings
// that do nothing.
func sandboxGroupFlagSet() (*flag.FlagSet, *options) {
	fs := newFlagSet()
	o := registerSandboxGroupFlags(fs)
	return fs, o
}

// sandboxVerbFlagSet is a verb's page: the group's flags plus its own.
func sandboxVerbFlagSet(verb string) *flag.FlagSet {
	fs, _ := sandboxGroupFlagSet()
	if v, ok := sandboxVerbs[verb]; ok && v.flags != nil {
		v.flags(fs, &sandboxCreateOptions{})
	}
	if sandboxVerbs[verb].json {
		fs.Bool(jsonFlag, false, "print JSON")
	}
	return fs
}

// --- dispatch ----------------------------------------------------------------

// sandboxCmd is the group's entry in the root's dispatch table.
func sandboxCmd(args []string, stdout, stderr io.Writer) int {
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
		fmt.Fprint(stderr, sandboxGroupUsage())
		return exitUsage
	}

	inv, err := newSandboxInvocation(verb, before, after)
	if err != nil {
		return exitFor(stderr, err)
	}
	inv.stdout, inv.stderr = stdout, stderr
	// THE PAINTER IS BUILT ONCE, HERE, for the invocation's own stdout: a verb
	// handed the invocation renders through the policy this decided, and no verb
	// constructs a second one (which is how one path ends up colouring a pipe).
	inv.painter = painterForStdout(stdout)
	if inv.help {
		fmt.Fprint(stdout, sandboxVerbUsage(verb))
		return exitOK
	}

	code, err := v.run(context.Background(), inv)
	if err != nil {
		return exitFor(stderr, err)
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

// sandboxHelpPage answers a request for a page rather than a sandbox: the group
// page for "" or "help", and VERB's page for `help VERB`.
//
// THE FLAGS BESIDE THE PAGE ARE STILL CHECKED, which is the policy stated above:
// help wins over them, but only after they have been parsed and validated. The
// chain is resolveConfigWith, the same one a run uses, so `sandbox -h
// -backend=nope` and `sandbox help -backend=nope` are refused for the same reason
// a run would be. Nothing is WIRED: a page needs no backend, so a host whose
// resolv.conf is the systemd stub cannot fail a request that asked for no sandbox.
func sandboxHelpPage(verb string, before, after []string, stdout, stderr io.Writer) int {
	wantVerb := ""
	flags := after
	if verb == "help" {
		// `help`'s own argv is an OPTIONAL verb followed by whatever flags were
		// written beside it. Resolve a known verb name FIRST; anything else is a
		// flag, and the chain below decides whether it parses.
		if len(flags) > 0 && !strings.HasPrefix(flags[0], "-") {
			wantVerb = flags[0]
			flags = flags[1:]
		}
	}

	args := append(slices.Clone(before), flags...)
	rootArgs, groupArgs := splitRootConfig(args)
	if _, _, _, err := resolveConfigWith(rootArgs, groupArgs, nil, nil,
		func(fs *flag.FlagSet) *sandboxVerbFlags {
			vf := &sandboxVerbFlags{}
			fs.BoolVar(&vf.help, "h", false, "print this page")
			fs.BoolVar(&vf.help, "help", false, "print this page")
			return vf
		}); err != nil {
		return exitFor(stderr, err)
	}

	if wantVerb != "" {
		if _, ok := sandboxVerbs[wantVerb]; !ok {
			return exitFor(stderr, usageErr(fmt.Errorf("no such sandbox verb %q", wantVerb)))
		}
		fmt.Fprint(stdout, sandboxVerbUsage(wantVerb))
		return exitOK
	}
	fmt.Fprint(stdout, sandboxGroupUsage())
	return exitOK
}

// splitSandboxArgs finds the VERB: the first token that is neither a flag nor a
// flag's value.
//
// The rule is the one internal/assetscmd's splitAssetsArgs implements, and it is
// stated in BOTH places because the two packages cannot share it: assetscmd must
// not import cmd/aiboxd, so sharing would drag this command's internals into a
// library package. Each file states the rule, and a test on either side pins it
// (`TestSandboxGroupFlagsAfterTheVerbTakeEffect` here,
// `TestDirIsAcceptedOnEitherSideOfTheVerb` there). A change to one without the
// other is the drift those two tests are for.
//
// A flag consumes the next token as its value only when written without "=" and
// it is not a boolean, which is the flag package's own rule. This must not read
// `sandbox -backend real list`'s "real" as the verb.
func splitSandboxArgs(args []string) (verb string, before, after []string) {
	fs, _ := sandboxGroupFlagSet()
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			// A separator with no verb yet: what follows is the verb, at the
			// caller's explicit request.
			if i+1 < len(args) {
				return args[i+1], before, args[i+2:]
			}
			return "", before, nil
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			return a, before, args[i+1:]
		}
		before = append(before, a)
		name, _, hasEq := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if hasEq || isBoolFlag(fs, name) {
			continue
		}
		// A non-boolean flag written without "=" takes the next token.
		if i+1 < len(args) {
			i++
			before = append(before, args[i])
		}
	}
	return "", args, nil
}

// isBoolFlag reports whether a flag called name takes NO value, so splitSandboxArgs
// knows whether the next token belongs to it.
//
// THE HELP PAIR IS ALWAYS BOOLEAN. -h and -help are not registered on the group's
// page set (a group page documents settings, not the page request), but they ARE on
// every argv: `sandbox stop -h -dns 192.0.2.53` must split -h from -dns, and a
// version of this that consulted the set alone would let -h swallow -dns and make
// 192.0.2.53 the verb.
func isBoolFlag(fs *flag.FlagSet, name string) bool {
	switch name {
	case "h", "help":
		return true
	}
	f := fs.Lookup(name)
	if f == nil {
		return false
	}
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

// --- the invocation ----------------------------------------------------------

// sandboxInvocation is everything one verb run needs: the parsed flags, the
// resolved Deps and repo, the verb's argv, and its streams.
type sandboxInvocation struct {
	verb    string
	opts    *options
	deps    *app.Deps
	repo    *app.Repo
	args    []string
	json    bool
	help    bool
	create  *sandboxCreateOptions
	stdout  io.Writer
	stderr  io.Writer
	painter cliui.Painter
	quiet   bool
	// stopSandbox is stop's use case, bound by newSandboxInvocation from the deps
	// it wired. A function field rather than a *app.StopSandbox so a test can bind
	// one and observe the call without re-wiring, exactly as sandboxCreateHook does
	// for create.
	stopSandbox func(ctx context.Context, sandboxID string) error
}

// newSandboxInvocation parses the group's flags and the verb's own, resolves the
// configuration and opens the backend.
//
// Nothing is printed and no sandbox is created here, so a usage or configuration
// error is answered before anything exists.
func newSandboxInvocation(verb string, before, after []string) (*sandboxInvocation, error) {
	// The group's flags first, then the verb's own argv: one chain, so -backend on
	// either side of the verb is the same flag and -config is read wherever it was
	// written.
	//
	// Two verbs need their argv separated before parsing, for one reason each:
	//
	//	exec  everything after `--` is the GUEST's argv: it must reach the guest
	//	      byte for byte and must never be read as one of our flags.
	//	get   the NAME precedes the flags an operator writes after it
	//	stop  (`sandbox get sb-1 -json`), and the flag package stops at the first
	//	      positional. A name is an ARGUMENT, not a flag value, so it is pulled
	//	      out here and the remaining tokens are parsed.
	flagArgs := append(slices.Clone(before), after...)
	var positional []string
	switch verb {
	case "exec":
		name, argv, head, err := splitExecArgs(after, verb)
		if err != nil {
			return nil, err
		}
		positional = append([]string{name}, argv...)
		flagArgs = append(slices.Clone(before), head...)
	case "get", "stop":
		gfs, _ := sandboxGroupFlagSet()
		names, rest := splitNameArg(after, gfs)
		positional = names
		flagArgs = append(slices.Clone(before), rest...)
	}

	// THE CONFIGURATION CHAIN IS resolveConfig's, and no second one exists. It
	// applies `-config`'s file, then AIBOXD_*, then the flags — the same
	// precedence `run` gets — and refuses a value it cannot use. Routing the group
	// through it is what makes `backend = "nope"` in a config file a refusal here
	// too, from either side of the group name.
	//
	// THE VERB'S OWN FLAGS ARE BOUND ON THE CHAIN'S SET, not on a second one. That
	// is what makes `sandbox create -image alpine` reach the command it builds: a
	// flag parsed into a set nobody reads is precisely the defect this file is
	// being repaired for.
	//
	// A NAME THE VERB OWNS IS SKIPPED BY THE DAEMON'S REGISTRATION (resolveConfigWith's
	// shadow), because create's -image and run's -image are two settings with two
	// defaults and binding both on one set panics. The verb's default is the one an
	// unwritten flag gets, which is the only coherent answer for a command that
	// owns the name.
	rootArgs, groupArgs := splitRootConfig(flagArgs)
	verbSet := &sandboxVerbFlags{}
	var shadow []string
	if v := sandboxVerbs[verb]; v.flags != nil {
		probe := newFlagSet()
		v.flags(probe, &sandboxCreateOptions{})
		probe.VisitAll(func(f *flag.Flag) { shadow = append(shadow, f.Name) })
	}
	opts, _, _, err := resolveConfigWith(rootArgs, groupArgs, nil, shadow,
		func(fs *flag.FlagSet) *sandboxVerbFlags {
			if v := sandboxVerbs[verb]; v.flags != nil {
				verbSet.create = &sandboxCreateOptions{}
				v.flags(fs, verbSet.create)
			}
			if sandboxVerbs[verb].json {
				fs.BoolVar(&verbSet.json, jsonFlag, false, "print JSON")
			}
			fs.BoolVar(&verbSet.help, "h", false, "print this verb's page")
			fs.BoolVar(&verbSet.help, "help", false, "print this verb's page")
			return verbSet
		})
	if err != nil {
		return nil, err
	}

	// A verb without CREATE's flags still has to be validated from the DEFAULTS a
	// create would use, so a page or a run never sees a bare zero. The test is
	// whether the verb OWNS -image (create's flag), not whether it registered
	// anything: list and get register only -q, and their zero image/memory/vcpus
	// would otherwise be refused as a create with -memory=0.
	create := verbSet.create
	if create == nil || !verbOwnsCreateFlags(verb) {
		create = &sandboxCreateOptions{
			image:  defaultDemoImage,
			memory: domain.MinMemoryMiB,
			vcpus:  defaultDemoVCPUs,
			quiet:  verbSet.create != nil && verbSet.create.quiet,
		}
	}
	if err := create.validate(); err != nil {
		return nil, err
	}

	// A page request ends here: every flag on the line has been parsed and every
	// setting checked, and nothing below this line can be reached by -h.
	if verbSet.help {
		return &sandboxInvocation{verb: verb, opts: opts, json: verbSet.json, help: true}, nil
	}

	// THE REAL-BACKEND REFUSAL COMES BEFORE ANY WIRING OR REPO. Wiring a real
	// backend is not a side effect this group can undo, and a repo is the state a
	// leaked sandbox would be missing from; refusing here means a refused command
	// has touched neither. The file comment states why the verb cannot have it.
	if opts.backend == backendReal && verbNeedsRealBackend(verb) {
		return nil, sandboxRealBackendRefusal(verb)
	}

	deps, err := sandboxGroupDepsFor(verb, opts, create)
	if err != nil {
		return nil, err
	}
	inv := &sandboxInvocation{
		verb:   verb,
		opts:   opts,
		deps:   deps,
		repo:   sandboxGroupRepo(),
		args:   positional,
		json:   verbSet.json,
		create: create,
		quiet:  create != nil && create.quiet,
	}
	// STOP WOULD ACTUALLY TEAR A MACHINE DOWN, so it is the one read-shaped verb
	// that needs the use case: it is built HERE, once, from the deps this
	// invocation wired, rather than by the body from a nil field.
	if verb == "stop" {
		inv.stopSandbox = app.NewStopSandbox(*deps, inv.repo).StopSandbox
	}
	return inv, nil
}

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
func splitNameArg(args []string, fs *flag.FlagSet) (names, rest []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") || a == "-" || a == "--" {
			out := slices.Clone(args[:i])
			return []string{a}, append(out, args[i+1:]...)
		}
		name, _, hasEq := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if hasEq || isBoolFlag(fs, name) {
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

// --- shared seams ------------------------------------------------------------

// sandboxGroupDeps is the production resolver: the backend's adapters AND the
// resolvers, resolved once per invocation.
//
// It is a variable so a test can stand in the fake set it built rather than
// re-wiring the application; the binary never reassigns it.
var sandboxGroupDeps = openSandboxDeps

// sandboxGroupRepo is the repo one invocation operates on. It is a variable for
// the same reason: `Repo` is in-process state, and a test must be able to seed the
// repo the verbs read so a workflow is provable in one process.
var sandboxGroupRepo = func() *app.Repo { return app.NewRepo() }

// verbNeedsRealBackend reports whether verb would reach a machine: it boots one
// (create), execs into one (exec), or tears one down (stop). Those are the verbs
// the in-process group cannot serve with -backend=real, for the reason the file
// comment states: a stop cannot reach a sandbox an earlier process booted, and a
// create or exec has no daemon to hand the machine to.
//
// list, get and help name no machine: they answer from the page table or the
// empty in-process repo, so they wire nothing and have nothing to refuse.
//
// THE DEFAULT IS REFUSE, and that is the safe direction for a verb this function
// has never heard of: a missing entry costs a user a clear refusal naming the
// daemon, while a wrongly-allowed entry costs a leaked VMM nobody can stop.
func verbNeedsRealBackend(verb string) bool {
	switch verb {
	case "list", "get", "help":
		return false
	}
	return true
}

// sandboxRealBackendRefusal is the error every live verb returns for
// -backend=real. It is a usage error (exit 2): the command line asks for
// something this command does not offer, and no host state was touched.
func sandboxRealBackendRefusal(verb string) error {
	return usageErr(fmt.Errorf(
		"aiboxd sandbox %s does not support -backend=%s: this command group runs in "+
			"process, so the VM it booted would keep running after it exits and no "+
			"later `aiboxd sandbox` invocation could stop it (the sandbox list lives "+
			"only in the process that created it); start the daemon and use the "+
			"daemon verbs instead — `aiboxd create`, `aiboxd run`, `aiboxd exec`, "+
			"`aiboxd stop`, `aiboxd start`, `aiboxd fs` — or use -backend=%s here "+
			"for the in-process flow", verb, backendReal, backendFake))
}

// sandboxCreateHook is the create verb's use-case call. A test replaces it to
// record the CreateCommand the verb submitted without booting a guest.
var sandboxCreateHook = func(deps *app.Deps, cmd app.CreateCommand) (*domain.Sandbox, error) {
	return app.NewCreateSandbox(*deps).CreateSandbox(context.Background(), cmd)
}

// openSandboxDeps is the production resolver: the backend's adapters, wired by
// openBackend, which is the one switch the daemon also uses.
//
// It takes the invocation's PARSED options, not a fresh registration, so -dns,
// -gid-policy and -backend are the ones the operator typed.
//
// The resolvers are resolved here because the provisioner refuses a create with
// none (ErrNoResolver), on the fake path too; a host whose resolv.conf names only
// the systemd stub is a named refusal rather than a guest that boots and cannot
// resolve.
//
// It is reached once per invocation. The resolved policy and resolver list are
// STORED on the invocation, so the create verb's command is built from them
// rather than deriving them a second time (where the second error could only be
// discarded).
func openSandboxDeps(opts *options) (*app.Deps, error) {
	if opts.backend == backendReal {
		if err := opts.realAssets(); err != nil {
			return nil, err
		}
	}
	policy, err := opts.resolveGIDPolicy()
	if err != nil {
		return nil, err
	}
	dns, err := opts.dnsServerList(resolvConfPathVar)
	if err != nil {
		return nil, err
	}
	a, err := openBackend(opts.backend, opts, policy, dns)
	if err != nil {
		return nil, err
	}
	capacity, err := opts.capacityOf()
	if err != nil {
		return nil, err
	}
	deps := buildDeps(a, opts.backend, sandboxGroupRepo(), capacity)
	opts.policy = policy
	opts.resolvedDNS = dns
	return &deps, nil
}

// sandboxGroupDepsFor is the one call site every verb's Deps come from.
//
// THE READ-ONLY VERBS AND THE PAGE WIRE NOTHING. `list` reads the empty
// in-process repository, `get` answers the named not-found from it, and `help`
// prints a page: none of the three reaches a machine, so resolving a resolver, an
// asset tree or a backend for them would only add ways to fail. `list` on a host
// whose resolv.conf names only the systemd stub is the concrete case: the system
// resolver list rejects it (ErrNoResolver), and a read that never resolves a name
// must not fail on it. `get` and `stop` additionally answer their named not-found
// from the repo WITHOUT consulting a machine handle, so a name this process never
// created is a deterministic answer rather than a wiring failure.
//
// `stop` is the one verb that touches a machine: it snapshots and tears down the
// machine it is handed, so it wires the whole backend even though the handle it
// names was not created here.
//
// -backend=real never reaches this function: newSandboxInvocation refuses it first
// for every verb, so the preflight below is a -backend=fake path.
func sandboxGroupDepsFor(verb string, opts *options, create *sandboxCreateOptions) (*app.Deps, error) {
	switch verb {
	case "list", "get", "help":
		return nil, nil
	}
	// -backend=real gates the real asset preflight, exactly as daemonMain does:
	// a real run refuses here, naming the missing asset, before a VM exists.
	if opts.backend == backendReal {
		if err := opts.realAssets(); err != nil {
			return nil, err
		}
	}
	return sandboxGroupDeps(opts)
}

// --- the record --------------------------------------------------------------

// sandboxRecord is the machine-readable shape of a sandbox, shared by `list
// -json` and `get -json` so the two cannot describe different facts.
//
// The field names are the stable contract a script reads: one word each, unit
// spelled in the name where the unit is not obvious.
type sandboxRecord struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Image     string `json:"image"`
	IP        string `json:"ip"`
	MemoryMiB int    `json:"memory_mib"`
	VCPUs     int    `json:"vcpus"`
	Machine   uint64 `json:"machine_ref"`
}

// recordOf projects a sandbox onto its record.
func recordOf(sb *domain.Sandbox) sandboxRecord {
	ip := ""
	if att := sb.Attachment(); att != nil {
		ip = att.IP
	}
	return sandboxRecord{
		ID:        sb.ID(),
		State:     sb.State().String(),
		Image:     sb.Image().String(),
		IP:        ip,
		MemoryMiB: int(sb.MemoryMiB()),
		VCPUs:     int(sb.VCPUs()),
		Machine:   uint64(sb.MachineRef()),
	}
}

// writeJSON emits one value as indented JSON followed by a newline.
func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// sandboxListHeader is the human table's column set, and the single definition of
// what a row carries. THE ORDER IS FIXED BY THE RENDERER: cliui.Table never pads the
// last column, so a Right-aligned numeric column must not be last — MEMORY and VCPUS
// are Right and sit where something follows them.
//
// CREATED IS DELIBERATELY ABSENT: domain.Sandbox has no creation timestamp (no
// CreatedAt and no time.Time), so the column could only be invented here, in the
// adapter, which is exactly where a fact that the domain does not hold must not
// come from.
var sandboxListHeader = []string{"NAME", "STATE", "MEMORY", "VCPUS", "IMAGE", "IP"}

// sandboxListAlign is sandboxListHeader's per-column alignment. The numeric
// columns are Right so their digits line up; the rest are Left.
var sandboxListAlign = []cliui.Align{
	cliui.Left, cliui.Left, cliui.Right, cliui.Right, cliui.Left, cliui.Left,
}

// sandboxRow is the human table's row for one sandbox, painted per p.
//
// Only the STATE cell is painted: it is the one cell that says whether the sandbox
// is usable, and a colour anywhere else would compete with it.
func sandboxRow(sb *domain.Sandbox, p cliui.Painter) []string {
	r := recordOf(sb)
	return []string{
		r.ID,
		paintState(r.State, p),
		strconv.Itoa(r.MemoryMiB),
		strconv.Itoa(r.VCPUs),
		r.Image,
		r.IP,
	}
}

// paintState styles the STATE cell: ready green, stopped dim, failed red. Any other
// state (pending, booting, stopping) is left plain rather than given a colour that
// would claim more than it knows.
func paintState(state string, p cliui.Painter) string {
	switch state {
	case domain.StateReady.String():
		return p.Green(state)
	case domain.StateStopped.String():
		return p.Dim(state)
	case domain.StateFailed.String():
		return p.Red(state)
	default:
		return state
	}
}

// sandboxTable renders rows through cliui.Table, which is where the column
// arithmetic lives: this command owns the column SET, and the renderer owns the
// layout.
func sandboxTable(rows [][]string, p cliui.Painter) string {
	return cliui.Table{
		Headers: sandboxListHeader,
		Rows:    rows,
		Align:   sandboxListAlign,
	}.Render(p)
}

// --- the verbs ---------------------------------------------------------------

// runSandboxCreate creates one sandbox, stores it and prints it.
func runSandboxCreate(ctx context.Context, inv *sandboxInvocation) (int, error) {
	cmd, err := sandboxCreateCommand(inv.opts, inv.create)
	if err != nil {
		return exitFail, err
	}
	code, _, err := runSandboxCreateWith(ctx, inv, cmd)
	return code, err
}

// runSandboxCreateWith is create's body for an ALREADY-BUILT command.
//
// It is the seam `run` uses: the daemon has resolved its own image, memory, vCPUs,
// gid policy and resolvers, and rebuilding them from a flag set would drop every
// one of those. Both callers store, print and report identically because both call
// this, and both get the aggregate back rather than looking it up again.
//
// THE AGGREGATE IS RETURNED. The demo needs it for its boot report, and fetching it
// back through repo.IDs()[0] would select whichever sandbox the map iterated to
// first once a second one exists.
func runSandboxCreateWith(_ context.Context, inv *sandboxInvocation, cmd app.CreateCommand) (int, *domain.Sandbox, error) {
	sb, err := sandboxCreateHook(inv.deps, cmd)
	if err != nil {
		return exitFail, nil, err
	}
	// The aggregate is STORED because every other verb reaches a sandbox through
	// the repo; a create that only printed would make `list` empty afterwards.
	inv.repo.Put(sb)

	if inv.json {
		if err := writeJSON(inv.stdout, recordOf(sb)); err != nil {
			return exitFail, sb, err
		}
		return exitOK, sb, nil
	}
	// STDOUT CARRIES ONLY WHAT A SCRIPT CONSUMES: the id, exactly as `list -q` and
	// `get -q` print it, so one capture works for all three. The sentence that says
	// what was created is human confirmation and goes to stderr.
	if _, err := fmt.Fprintln(inv.stdout, sb.ID()); err != nil {
		return exitFail, sb, err
	}
	r := recordOf(sb)
	fmt.Fprintf(inv.stderr, "created %s (%s, %s)\n", r.ID, r.Image, r.State)
	return exitOK, sb, nil
}

// sandboxCreateCommand builds the use case's command from the parsed flags and
// the operator settings the chain resolved.
//
// The two settings that are not create's own flags are read from the RESOLVED
// options, and resolved HERE from the values the chain left: -gid-policy and -dns
// are group settings, and a create that ignored them would launch a guest whose
// uid policy and resolvers differ from what the operator wrote. Reading them from
// the chain's own fields — rather than from a copy openSandboxDeps happens to have
// stored — keeps that true however the backend was wired, including in a test that
// supplies its own Deps.
func sandboxCreateCommand(opts *options, c *sandboxCreateOptions) (app.CreateCommand, error) {
	policy, err := opts.resolveGIDPolicy()
	if err != nil {
		return app.CreateCommand{}, err
	}
	dns, err := opts.dnsServerList(resolvConfPathVar)
	if err != nil {
		return app.CreateCommand{}, err
	}
	return app.CreateCommand{
		Image:     c.image,
		MemoryMiB: c.memory,
		VCPUs:     c.vcpus,
		GIDPolicy: policy,
		DNS:       dns,
	}, nil
}

// runSandboxList prints every sandbox in the repo.
//
// THREE OUTPUTS, one per switch, and the two machine ones are exact: -json is the
// record array, -q is the ids one per line with nothing else, and the default is the
// cliui table. An EMPTY repo is exit 0 with empty stdout in all three, and the
// sentence explaining why moves to stderr — human context, not data.
func runSandboxList(_ context.Context, inv *sandboxInvocation) (int, error) {
	ids := inv.repo.IDs()
	records := make([]sandboxRecord, 0, len(ids))
	rows := make([][]string, 0, len(ids))
	for _, id := range ids {
		sb, err := inv.repo.Get(id)
		if err != nil {
			return exitFail, err
		}
		records = append(records, recordOf(sb))
		rows = append(rows, sandboxRow(sb, inv.painter))
	}

	if inv.json {
		if err := writeJSON(inv.stdout, records); err != nil {
			return exitFail, err
		}
		return exitOK, nil
	}
	if inv.quiet {
		for _, id := range ids {
			if _, err := fmt.Fprintln(inv.stdout, id); err != nil {
				return exitFail, err
			}
		}
		if len(ids) == 0 {
			return exitOK, emptyListNote(inv)
		}
		return exitOK, nil
	}
	if len(rows) == 0 {
		return exitOK, emptyListNote(inv)
	}
	fmt.Fprint(inv.stdout, sandboxTable(rows, inv.painter))
	return exitOK, nil
}

// emptyListNote explains, on stderr, why an empty list is empty.
//
// The fact is about THIS process: app.Repo is in-memory and nothing persists it, so
// an invocation cannot see a sandbox an earlier one created. The sentence says that
// and nothing about a lifetime it cannot observe.
func emptyListNote(inv *sandboxInvocation) error {
	_, err := fmt.Fprintln(inv.stderr,
		"no sandboxes: this process holds none (a sandbox lives only in the process that created it)")
	return err
}

// runSandboxGet prints one sandbox: the record under -json, the bare id under -q,
// and otherwise the same table `list` prints with its one row.
func runSandboxGet(_ context.Context, inv *sandboxInvocation) (int, error) {
	if len(inv.args) != 1 {
		return exitUsage, usageErr(errors.New("aiboxd sandbox get NAME"))
	}
	sb, err := inv.repo.Get(inv.args[0])
	if err != nil {
		return exitFail, err
	}
	if inv.json {
		if err := writeJSON(inv.stdout, recordOf(sb)); err != nil {
			return exitFail, err
		}
		return exitOK, nil
	}
	if inv.quiet {
		_, err := fmt.Fprintln(inv.stdout, sb.ID())
		return exitOK, err
	}
	fmt.Fprint(inv.stdout, sandboxTable([][]string{sandboxRow(sb, inv.painter)}, inv.painter))
	return exitOK, nil
}

// runSandboxExec runs one command in a ready sandbox, forwards its output as it
// arrives, and returns the GUEST's exit code as this process's status.
//
// # THE STREAMING PATH, AND WHY
//
// It uses app.RunCommand, the streaming use case, not app.ExecProcess. The
// buffered one returns both streams as []byte at exit, so this verb had to write
// all of stdout and then all of stderr — which SERIALISES them. A guest that wrote
// "e" to stderr and then "o" to stdout came out "o" then "e": a reordering bug, not
// a buffering nit, and it is what the previous version printed.
//
// # THE EXACT ORDERING GUARANTEE
//
// ports.ExecStream carries TWO channels (ports/exec_stream.go:59,63), not one
// ordered channel, so full interleaving is NOT expressible through it and this verb
// does not claim it. What is guaranteed:
//
//  1. Each stream's own chunks reach stdout/stderr in the order the guest produced
//     them — the channels are per-stream and FIFO.
//  2. A chunk is forwarded as its channel delivers it, so output written BEFORE the
//     command exits is delivered before this verb returns (it is not buffered to
//     EOF).
//  3. Across the two streams, a chunk that is ready when this loop selects is
//     written before the next one; when both channels are ready at once the select
//     picks one arbitrarily, which is the one thing a two-channel port cannot order.
//
// That is the strongest statement the port supports, and it is the one exec -h now
// makes.
//
// The guest's exit code is the process's, unchanged (int(res.ExitCode)). A CLI-side
// failure is exitFail and is told apart from a guest that exited 1 by the FAILED:
// line on stderr, not by the number; see sandboxExecExitStatus for why the guest's
// range is not escaped.
func runSandboxExec(ctx context.Context, inv *sandboxInvocation) (int, error) {
	if len(inv.args) == 0 {
		return exitUsage, usageErr(errors.New("aiboxd sandbox exec NAME -- CMD [ARG...]"))
	}
	name, argv := inv.args[0], inv.args[1:]
	stream, err := app.NewRunCommand(*inv.deps, inv.repo).RunCommand(ctx, name, commandFrom(argv))
	if err != nil {
		// A Start-time error: the command never ran, so there is no exit code to
		// pass through. This is the one path that is the CLI's own failure.
		return exitFail, err
	}

	// The exit code is fetched CONCURRENTLY, so a guest that exits while the
	// readers are still draining cannot delay the readers behind a Wait that
	// outlives its output. Wait's ctx bounds the caller's patience, not the guest.
	type waitResult struct {
		code int
		err  error
	}
	waited := make(chan waitResult, 1)
	go func() {
		res, err := stream.Wait(ctx)
		waited <- waitResult{code: int(res.ExitCode), err: err}
	}()

	// TWO readers and ONE writer is what the port describes. Each reader can only
	// write its own stream and can only be blocked by that stream's own writer, so
	// neither stream starves the other, and chunks arrive in their channel's order.
	writeErrs := make(chan error, 2)
	go writeChunks(inv.stdout, stream.Stdout(), writeErrs)
	go writeChunks(inv.stderr, stream.Stderr(), writeErrs)

	for range 2 {
		if err := <-writeErrs; err != nil {
			return exitFail, err
		}
	}

	w := <-waited
	if w.err != nil {
		// The exit code could not be obtained, so there is nothing to pass through
		// and the CLI reports its own failure rather than inventing a code.
		return exitFail, fmt.Errorf("wait for the guest command: %w", w.err)
	}
	// THE GUEST'S CODE, UNCHANGED. There is no >>8 and no clamping: a guest that
	// exited 255 makes this process exit 255.
	return w.code, nil
}

// writeChunks forwards one stream's chunks to w until the channel closes, then
// reports the first write error (or nil for a clean end of stream) on done.
//
// It is the write half of the drain, one goroutine per stream: the port says the
// channels are read concurrently so neither starves the other
// (ports/exec_stream.go:35-38), and a single goroutine ranging over both would be
// exactly the serialisation this verb exists to stop doing.
func writeChunks(w io.Writer, chunks <-chan []byte, done chan<- error) {
	for chunk := range chunks {
		if _, err := w.Write(chunk); err != nil {
			// Drain the rest without writing: the adapter closes the channel, and
			// leaving it unread would hold the pump open.
			for range chunks {
			}
			done <- err
			return
		}
	}
	done <- nil
}

// wantsHelp reports whether argv asks for a page: -h or -help, in any spelling.
//
// It is read BEFORE the flags are parsed, in one place only (splitExecArgs), and
// only to decide whether the `--` separator is required. The policy that a page is
// answered only after the other flags are parsed is kept by newSandboxInvocation,
// which parses them regardless of this answer.
func wantsHelp(args []string) bool {
	for _, a := range args {
		switch a {
		case "-h", "--h", "-help", "--help":
			return true
		}
	}
	return false
}

// splitExecArgs separates the sandbox name from the guest command, which must
// follow `--`, using the sandbox GROUP's flags and messages.
//
// The separator is required rather than inferred: without it, a guest argument
// beginning with "-" would be parsed as one of this command's own flags, and
// guessing which token was the sandbox and which the program is the ambiguity
// the separator removes.
func splitExecArgs(args []string, verb string) (name string, argv []string, head []string, err error) {
	fs, _ := sandboxGroupFlagSet()
	return splitExecArgsWithFlags(args, verb, fs,
		"aiboxd sandbox "+verb, "aiboxd sandbox "+verb+" NAME -- CMD [ARG...]")
}

// splitExecArgsWithFlags is splitExecArgs with the flag set and the program name
// the messages quote, so the TOP-LEVEL exec can share it: its errors must say
// `aiboxd exec ...`, and its positionals must be split against the daemon verb's
// page rather than the group's.
//
// `label` is the two-word command that appears in the first error ("`<label>`
// needs ..."), and `usage` is the one-line usage the other two errors quote.
func splitExecArgsWithFlags(args []string, verb string, fs *flag.FlagSet, label, usage string) (name string, argv []string, head []string, err error) {
	sep := slices.Index(args, "--")
	if sep < 0 {
		// A page request needs no guest command: `sandbox exec -h` is a request for
		// the page, and the separator is a fact about the ARGV rather than about
		// the page. Any other missing separator is the usage error below.
		if wantsHelp(args) {
			return "", nil, slices.Clone(args), nil
		}
		return "", nil, nil, usageErr(fmt.Errorf("`%s` needs -- before the command: %s",
			label, usage))
	}
	// The tokens before the separator are the GROUP's flags and the NAME, in
	// either order: `sandbox exec -backend=fake sb-1 -- cmd` is as valid as
	// `sandbox -backend=fake exec sb-1 -- cmd`. They are returned unsplit so the
	// CALLER parses them on its own flag set — parsing them here would fill a
	// throwaway set and drop what the operator typed.
	if sep+1 >= len(args) {
		return "", nil, nil, usageErr(fmt.Errorf("`%s` needs a command after --", label))
	}
	name, head, err = lastPositionalWith(fs, args[:sep])
	if err != nil {
		return "", nil, nil, err
	}
	if name == "" {
		return "", nil, nil, usageErr(errors.New(usage))
	}
	return name, args[sep+1:], head, nil
}

// lastPositional reports which token of a head would be the flag package's one
// remaining argument, and returns the head WITHOUT it, ready for parsing, using
// the sandbox GROUP's flags.
func lastPositional(head []string) (name string, rest []string, err error) {
	fs, _ := sandboxGroupFlagSet()
	return lastPositionalWith(fs, head)
}

// lastPositionalWith is lastPositional with an explicit flag set, so the
// top-level exec splits against its own page (the daemon's flags plus the verb's)
// rather than the group's: a flag only ONE of the two registers must still be
// "a flag and does it take a value" for the verb that has it.
//
// The flag package stops at its first positional, so the name is the last token
// that is neither a flag nor a flag's value. A boolean flag (or one written with
// "=") consumes nothing, which is why isBoolFlag decides here too.
func lastPositionalWith(fs *flag.FlagSet, head []string) (name string, rest []string, err error) {
	rest = make([]string, 0, len(head))
	for i := 0; i < len(head); i++ {
		a := head[i]
		rest = append(rest, a)
		if !strings.HasPrefix(a, "-") || a == "-" {
			// A positional. Anything after it is the caller's mistake, and the
			// parse below reports it as such.
			continue
		}
		flagName, _, hasEq := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if hasEq || isBoolFlag(fs, flagName) {
			continue
		}
		if i+1 < len(head) {
			i++
			rest = append(rest, head[i])
		}
	}
	// The name is the LAST positional-shaped token; everything else in rest is a
	// flag or a flag's value.
	for i := len(rest) - 1; i >= 0; i-- {
		if strings.HasPrefix(rest[i], "-") && rest[i] != "-" {
			continue
		}
		name = rest[i]
		return name, append(slices.Clone(rest[:i]), rest[i+1:]...), nil
	}
	return "", rest, nil
}

// commandFrom is the guest command for an argv.
func commandFrom(argv []string) ports.Command {
	return ports.Command{Path: argv[0], Args: argv[1:]}
}

// runSandboxStop stops one sandbox. A second stop is a no-op that succeeds.
//
// STDOUT IS EMPTY in the human path: a stop is state a script re-runs, and the id it
// already knows is not data. `stopped ...` is confirmation for the person and goes to
// stderr, where the state it reached is what they read.
func runSandboxStop(ctx context.Context, inv *sandboxInvocation) (int, error) {
	if len(inv.args) != 1 {
		return exitUsage, usageErr(errors.New("aiboxd sandbox stop NAME"))
	}
	// THE NAME IS ANSWERED FROM THE REPO FIRST. Invoking the use case for an id
	// this process does not hold would acquire the sandbox lock and build a handle
	// for a sandbox nobody created, and the answer would be an accident of the
	// wiring rather than the not-found the repo already knows. A hit means the
	// sandbox exists AND has the deps to be torn down, which is what the seam
	// proves before the use case runs.
	if _, err := inv.repo.Get(inv.args[0]); err != nil {
		return exitFail, err
	}
	if inv.stopSandbox == nil {
		return exitFail, errors.New("aiboxd sandbox stop has no use case bound")
	}
	if err := inv.stopSandbox(ctx, inv.args[0]); err != nil {
		return exitFail, err
	}
	sb, err := inv.repo.Get(inv.args[0])
	if err != nil {
		return exitFail, err
	}
	if inv.json {
		if err := writeJSON(inv.stdout, recordOf(sb)); err != nil {
			return exitFail, err
		}
		return exitOK, nil
	}
	fmt.Fprintf(inv.stderr, "stopped %s: state=%s\n", sb.ID(), sb.State())
	return exitOK, nil
}

// runSandboxHelp prints the group page, or one verb's page.
//
// It is reachable as a verb (`sandbox help [VERB]`); sandboxDispatch answers
// `help` before an invocation is built, because a page needs no backend, and this
// body is what a direct call (a test, or `help` reached through the table) gets.
// The verb is checked against the TABLE, so a verb that is dispatched is one that
// can be asked about.
func runSandboxHelp(_ context.Context, inv *sandboxInvocation) (int, error) {
	if len(inv.args) == 0 {
		fmt.Fprint(inv.stdout, sandboxGroupUsage())
		return exitOK, nil
	}
	if len(inv.args) > 1 {
		return exitUsage, usageErr(errors.New("aiboxd sandbox help [VERB]"))
	}
	if _, ok := sandboxVerbs[inv.args[0]]; !ok {
		return exitUsage, usageErr(fmt.Errorf("no such sandbox verb %q", inv.args[0]))
	}
	fmt.Fprint(inv.stdout, sandboxVerbUsage(inv.args[0]))
	return exitOK, nil
}
