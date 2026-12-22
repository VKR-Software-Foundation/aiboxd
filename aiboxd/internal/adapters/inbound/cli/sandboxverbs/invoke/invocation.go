package invoke

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"flag"
	"io"
	"slices"

	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/deps"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/flags"
	"aiboxd/internal/adapters/inbound/cli/ui"
	cmdp "aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
)

// This file turns one parsed argv into the Invocation a verb body runs
// against: it parses the group's flags and the verb's own, resolves the
// configuration chain, opens the backend and binds the use cases.
//
// It is separate from sandbox.go because it is the seam between ARGV and a
// running verb, and from the verbs because nothing here creates or reads a
// sandbox: a usage or configuration error is answered before anything exists.

// Invocation is everything one verb run needs: the parsed flags, the
// resolved Deps and repo, the verb's argv, and its streams.
type Invocation struct {
	Verb    string
	Options *options.Options
	Flags   *options.SandboxCreateOptions
	Deps    *sandbox.Deps
	CmdDeps *cmdp.Deps
	Repo    *sandbox.Repo
	Args    []string
	JSON    bool
	Help    bool
	Stdout  io.Writer
	Stderr  io.Writer
	Painter ui.Painter
	Quiet   bool
	// Stop is stop's use case, bound by New from the deps it wired. A function
	// field rather than a *sandbox.StopSandbox so a test can bind one and observe
	// the call without re-wiring; create has no such seam and runs the use case
	// directly from the explicitly injected inv.Deps.
	Stop func(ctx context.Context, sandboxID string) error
}

// DemoWiring is the command and stop wiring the demo seam needs, supplied by
// the daemon that owns it rather than rebuilt by the demo.
type DemoWiring struct {
	CmdDeps *cmdp.Deps
	Stop    func(context.Context, string) error
}

// New parses the group's flags and the verb's own, resolves the configuration
// and opens the backend.
//
// Nothing is printed and no sandbox is created here, so a usage or configuration
// error is answered before anything exists.
func New(verb string, before, after []string) (*Invocation, error) {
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
		gfs, _ := flags.GroupFlagSet()
		names, rest := options.SplitNameArg(after, gfs)
		positional = names
		flagArgs = append(slices.Clone(before), rest...)
	}

	// THE CONFIGURATION CHAIN IS options.ResolveConfig's, and no second one exists. It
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
	// A NAME THE VERB OWNS IS SKIPPED BY THE DAEMON'S REGISTRATION (options.ResolveConfigWith's
	// shadow), because create's -image and run's -image are two settings with two
	// defaults and binding both on one set panics. The verb's default is the one an
	// unwritten flag gets, which is the only coherent answer for a command that
	// owns the name.
	rootArgs, groupArgs := options.SplitRootConfig(flagArgs)
	verbSet := &options.SandboxVerbFlags{}
	var shadow []string
	probe := options.NewFlagSet()
	flags.RegisterVerb(probe, verb, &options.SandboxVerbFlags{})
	probe.VisitAll(func(f *flag.Flag) { shadow = append(shadow, f.Name) })
	opts, _, _, err := options.ResolveConfigWith(rootArgs, groupArgs, nil, shadow,
		func(fs *flag.FlagSet) *options.SandboxVerbFlags {
			flags.RegisterVerb(fs, verb, verbSet)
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
	create := verbSet.Create
	if create == nil {
		create = &options.SandboxCreateOptions{
			Image:  flags.DefaultDemoImage,
			Memory: sandbox.MinMemoryMiB,
			VCPUs:  flags.DefaultDemoVCPUs,
		}
	}
	if err := create.Validate(); err != nil {
		return nil, err
	}

	// A page request ends here: every flag on the line has been parsed and every
	// setting checked, and nothing below this line can be reached by -h.
	if verbSet.Help {
		return &Invocation{Verb: verb, Options: opts, JSON: verbSet.JSON, Help: true}, nil
	}

	// THE REAL-BACKEND REFUSAL COMES BEFORE ANY WIRING OR REPO. Wiring a real
	// backend is not a side effect this group can undo, and a repo is the state a
	// leaked sandbox would be missing from; refusing here means a refused command
	// has touched neither. The file comment states why the verb cannot have it.
	if opts.Backend() == options.BackendReal && deps.NeedsRealBackend(verb) {
		return nil, deps.RealBackendRefusal(verb)
	}

	d, err := deps.GroupDepsFor(verb, opts, create)
	if err != nil {
		return nil, err
	}
	// The command slice's wiring is DERIVED from the lifecycle half here rather
	// than opened a second time: a second agent dialler would be a second guest
	// channel, and the streaming seam has to be the one wiring.SelectStream picks for the
	// backend. nil stays nil (the read-only verbs wire nothing at all).
	var cmdDeps *cmdp.Deps
	if d != nil {
		control, _ := d.GuestAgent.(cmdp.GuestAgent)
		cd := cmdp.Deps{
			Deps:    *d,
			Control: control,
			Stream:  deps.GroupStream(opts.Backend(), d),
		}
		cmdDeps = &cd
	}
	inv := &Invocation{
		Verb:    verb,
		Options: opts,
		Deps:    d,
		CmdDeps: cmdDeps,
		Repo:    deps.GroupRepo(),
		Args:    positional,
		JSON:    verbSet.JSON,
		Flags:   create,
		Quiet:   create != nil && create.Quiet,
	}
	// STOP WOULD ACTUALLY TEAR A MACHINE DOWN, so it is the one read-shaped verb
	// that needs the use case: it is built HERE, once, from the deps this
	// invocation wired, rather than by the body from a nil field.
	if verb == "stop" {
		inv.Stop = sandbox.NewStopSandbox(*d, inv.Repo).StopSandbox
	}
	return inv, nil
}

// splitExecArgs separates the sandbox name from the guest command, which must
// follow `--`, using the sandbox GROUP's flags and messages.
//
// The separator is required rather than inferred: without it, a guest argument
// beginning with "-" would be parsed as one of this command's own flags, and
// guessing which token was the sandbox and which the program is the ambiguity
// the separator removes.
func splitExecArgs(args []string, verb string) (name string, argv []string, head []string, err error) {
	fs, _ := flags.GroupFlagSet()
	return splitExecArgsWithFlags(args, verb, fs,
		"aiboxd sandbox-dev "+verb, "aiboxd sandbox-dev "+verb+" NAME -- CMD [ARG...]")
}

// splitExecArgsWithFlags is splitExecArgs with the flag set and the program name
// the messages quote, so the TOP-LEVEL exec can share it: its errors must say
// `aiboxd exec ...`, and its positionals must be split against the daemon verb's
// page rather than the group's.
func splitExecArgsWithFlags(args []string, verb string, fs *flag.FlagSet, label, usage string) (string, []string, []string, error) {
	return options.SplitExecArgsWithFlags(args, verb, fs, label, usage)
}
