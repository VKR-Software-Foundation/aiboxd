package sandboxverbs

import (
	"aiboxd/internal/delivery/cli/options"
	"context"
	"flag"
	"io"
	"slices"

	cmdp "aiboxd/internal/contexts/command"
	"aiboxd/internal/contexts/sandbox"
	"aiboxd/internal/delivery/cli/ui"
)

// This file turns one parsed argv into the sandboxInvocation a verb body runs
// against: it parses the group's flags and the verb's own, resolves the
// configuration chain, opens the backend and binds the use cases.
//
// It is separate from sandbox.go because it is the seam between ARGV and a
// running verb, and from the verbs because nothing here creates or reads a
// sandbox: a usage or configuration error is answered before anything exists.

// sandboxInvocation is everything one verb run needs: the parsed flags, the
// resolved Deps and repo, the verb's argv, and its streams.
type sandboxInvocation struct {
	verb    string
	opts    *options.Options
	deps    *sandbox.Deps
	cmdDeps *cmdp.Deps
	repo    *sandbox.Repo
	args    []string
	json    bool
	help    bool
	create  *options.SandboxCreateOptions
	stdout  io.Writer
	stderr  io.Writer
	painter cliui.Painter
	quiet   bool
	// stopSandbox is stop's use case, bound by newSandboxInvocation from the deps
	// it wired. A function field rather than a *sandbox.StopSandbox so a test can bind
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
	if v := sandboxVerbs[verb]; v.flags != nil {
		probe := options.NewFlagSet()
		v.flags(probe, &options.SandboxCreateOptions{})
		probe.VisitAll(func(f *flag.Flag) { shadow = append(shadow, f.Name) })
	}
	opts, _, _, err := options.ResolveConfigWith(rootArgs, groupArgs, nil, shadow,
		func(fs *flag.FlagSet) *options.SandboxVerbFlags {
			if v := sandboxVerbs[verb]; v.flags != nil {
				verbSet.Create = &options.SandboxCreateOptions{}
				v.flags(fs, verbSet.Create)
			}
			if sandboxVerbs[verb].json {
				fs.BoolVar(&verbSet.JSON, options.JSONFlagName, false, "print JSON")
			}
			fs.BoolVar(&verbSet.Help, "h", false, "print this verb's page")
			fs.BoolVar(&verbSet.Help, "help", false, "print this verb's page")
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
	if create == nil || !verbOwnsCreateFlags(verb) {
		create = &options.SandboxCreateOptions{
			Image:  defaultDemoImage,
			Memory: sandbox.MinMemoryMiB,
			VCPUs:  defaultDemoVCPUs,
			Quiet:  verbSet.Create != nil && verbSet.Create.Quiet,
		}
	}
	if err := create.Validate(); err != nil {
		return nil, err
	}

	// A page request ends here: every flag on the line has been parsed and every
	// setting checked, and nothing below this line can be reached by -h.
	if verbSet.Help {
		return &sandboxInvocation{verb: verb, opts: opts, json: verbSet.JSON, help: true}, nil
	}

	// THE REAL-BACKEND REFUSAL COMES BEFORE ANY WIRING OR REPO. Wiring a real
	// backend is not a side effect this group can undo, and a repo is the state a
	// leaked sandbox would be missing from; refusing here means a refused command
	// has touched neither. The file comment states why the verb cannot have it.
	if opts.Backend() == options.BackendReal && verbNeedsRealBackend(verb) {
		return nil, sandboxRealBackendRefusal(verb)
	}

	deps, err := sandboxGroupDepsFor(verb, opts, create)
	if err != nil {
		return nil, err
	}
	// The command slice's wiring is DERIVED from the lifecycle half here rather
	// than opened a second time: a second agent dialler would be a second guest
	// channel, and the streaming seam has to be the one options.SelectStream picks for the
	// backend. nil stays nil (the read-only verbs wire nothing at all).
	var cmdDeps *cmdp.Deps
	if deps != nil {
		control, _ := deps.GuestAgent.(cmdp.GuestAgent)
		d := cmdp.Deps{
			Deps:    *deps,
			Control: control,
			Stream:  sandboxGroupStream(opts.Backend(), deps),
		}
		cmdDeps = &d
	}
	inv := &sandboxInvocation{
		verb:    verb,
		opts:    opts,
		deps:    deps,
		cmdDeps: cmdDeps,
		repo:    sandboxGroupRepo(),
		args:    positional,
		json:    verbSet.JSON,
		create:  create,
		quiet:   create != nil && create.Quiet,
	}
	// STOP WOULD ACTUALLY TEAR A MACHINE DOWN, so it is the one read-shaped verb
	// that needs the use case: it is built HERE, once, from the deps this
	// invocation wired, rather than by the body from a nil field.
	if verb == "stop" {
		inv.stopSandbox = sandbox.NewStopSandbox(*deps, inv.repo).StopSandbox
	}
	return inv, nil
}

// splitNameArg is options' names-vs-flags split under this package's name.
func splitNameArg(args []string, fs *flag.FlagSet) (names, rest []string) {
	return options.SplitNameArg(args, fs)
}
