package deps

import (
	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"fmt"

	"aiboxd/internal/composition/wiring"
	cmdp "aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
)

// This file holds the sandbox group's SHARED SEAMS: the indirections a test
// stands in front of (the deps resolver, the streamer, the repo, the create hook),
// and the wiring that fills them.
//
// It is separate from the verbs because these are the group's collaboration
// points rather than any one verb's behaviour: a reader asking "what can a test
// replace" gets one file, and the verbs get to say what they do.
// --- shared seams ------------------------------------------------------------

// GroupDeps is the production resolver: the backend's adapters AND the
// resolvers, resolved once per invocation.
//
// It is a variable so a test can stand in the fake set it built rather than
// re-wiring the application; the binary never reassigns it.
var GroupDeps = Open

// GroupStream is the command slice's streaming half for one invocation,
// selected from the backend the group opened.
//
// It is a variable for the same reason GroupDeps is: a test that stands in
// its own Deps must also be able to stand in the streamer, because the stream a
// verb reads (and the exit code it forwards) is that object. The default derives
// it from the lifecycle half's runtime — the lifecycle runtime's recorder is
// derived in composition/wiring — so a test that only stubs GroupDeps
// still gets a working, backend-correct stream.
var GroupStream = func(backend string, deps *sandbox.Deps) cmdp.ExecStreamer {
	return wiring.SelectStreamFor(backend, deps.Runtime)
}

// GroupRepo is the repo one invocation operates on. It is a variable for
// the same reason: `Repo` is in-process state, and a test must be able to seed the
// repo the verbs read so a workflow is provable in one process.
var GroupRepo = func() *sandbox.Repo { return sandbox.NewRepo() }

// NeedsRealBackend reports whether verb would reach a machine: it boots one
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
func NeedsRealBackend(verb string) bool {
	switch verb {
	case "list", "get", "help":
		return false
	}
	return true
}

// RealBackendRefusal is the error every live verb returns for
// -backend=real. It is a usage error (exit 2): the command line asks for
// something this command does not offer, and no host state was touched.
func RealBackendRefusal(verb string) error {
	return options.UsageErr(fmt.Errorf(
		"aiboxd sandbox-dev %s does not support -backend=%s: this command group runs in "+
			"process, so the VM it booted would keep running after it exits and no "+
			"later `aiboxd sandbox-dev` invocation could stop it (the sandbox list lives "+
			"only in the process that created it); start the daemon and use the "+
			"daemon verbs instead — `aiboxd create`, `aiboxd run`, `aiboxd exec`, "+
			"`aiboxd stop`, `aiboxd start`, `aiboxd fs` — or use -backend=%s here "+
			"for the in-process flow", verb, options.BackendReal, options.BackendFake))
}

// CreateHook is the create verb's use-case call. A test replaces it to
// record the CreateCommand the verb submitted without booting a guest.
var CreateHook = func(deps *sandbox.Deps, cmd sandbox.CreateCommand) (*sandbox.Sandbox, error) {
	return sandbox.NewCreateSandbox(*deps).CreateSandbox(context.Background(), cmd)
}

// ResolvConfPath is which host file the resolver derivation reads. It is a
// package-level FUNC rather than a passed-in string so a test states its host
// without threading a parameter through every caller; production always returns
// the documented default.
var ResolvConfPath = func() string { return options.DefaultResolvConfPath() }

// ResolvFallbackPath is the fallback resolv.conf read when the primary names
// only loopback nameservers. A test overrides it alongside ResolvConfPath.
var ResolvFallbackPath = func() string { return options.SystemdResolvedUpstreamPath() }

// Open is the production resolver: the backend's adapters, wired by
// backend.Open, which is the one switch the daemon also uses.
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
// passed to backend.Open to construct the adapters; they are NOT stored on
// sandbox.Deps, so the create verb re-derives them from the same parsed options
// in sandboxCreateCommand.
func Open(opts *options.Options) (*sandbox.Deps, error) {
	if opts.Backend() == options.BackendReal {
		if err := opts.RealAssets(); err != nil {
			return nil, err
		}
	}
	policy, err := opts.ResolveGIDPolicy()
	if err != nil {
		return nil, err
	}
	dns, err := opts.DNSServerList(ResolvConfPath(), ResolvFallbackPath())
	if err != nil {
		return nil, err
	}
	a, err := backend.Open(opts.Backend(), opts, policy, dns, 0)
	if err != nil {
		return nil, err
	}
	capacity, err := opts.CapacityOf()
	if err != nil {
		return nil, err
	}
	deps := backend.BuildDeps(a, opts.Backend(), GroupRepo(), capacity, sandbox.NewMachines(), sandbox.NewLocks())
	return &deps, nil
}

// GroupDepsFor is the one call site every verb's Deps come from.
//
// THE READ-ONLY VERBS AND THE PAGE WIRE NOTHING. `list` reads the empty
// in-process repository, `get` answers the named not-found from it, and `help`
// prints a page: none of the three reaches a machine, so resolving a resolver, an
// asset tree or a backend for them would only add ways to options.Fail. `list` on a host
// whose resolv.conf names only the systemd stub is the concrete case: the system
// resolver list rejects it (ErrNoResolver), and a read that never resolves a name
// must not options.Fail on it. `get` and `stop` additionally answer their named not-found
// from the repo WITHOUT consulting a machine handle, so a name this process never
// created is a deterministic answer rather than a wiring failure.
//
// `stop` is the one verb that touches a machine: it snapshots and tears down the
// machine it is handed, so it wires the whole backend even though the handle it
// names was not created here.
//
// -backend=real never reaches this function: invoke.New refuses it first
// for every verb, so the preflight below is a -backend=fake path.
func GroupDepsFor(verb string, opts *options.Options, create *options.SandboxCreateOptions) (*sandbox.Deps, error) {
	switch verb {
	case "list", "get", "help":
		return nil, nil
	}
	// -backend=real gates the real asset preflight, exactly as daemonMain does:
	// a real run refuses here, naming the missing asset, before a VM exists.
	if opts.Backend() == options.BackendReal {
		if err := opts.RealAssets(); err != nil {
			return nil, err
		}
	}
	return GroupDeps(opts)
}
