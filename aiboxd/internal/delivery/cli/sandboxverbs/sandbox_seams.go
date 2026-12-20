package sandboxverbs

import (
	"aiboxd/internal/delivery/cli/backend"
	"aiboxd/internal/delivery/cli/options"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"

	cmdp "aiboxd/internal/contexts/command"
	"aiboxd/internal/contexts/sandbox"
	"aiboxd/internal/delivery/cli/ui"
	"aiboxd/internal/testkit/fake"
)

// This file holds the sandbox group's SHARED SEAMS: the indirections a test
// stands in front of (the deps resolver, the streamer, the repo, the create hook),
// the wiring that fills them, and the record/table rendering every verb prints.
//
// It is separate from the verbs because these are the group's collaboration
// points rather than any one verb's behaviour: a reader asking "what can a test
// replace, and what does a row carry" gets one file, and the verbs get to say
// what they do.
// --- shared seams ------------------------------------------------------------

// sandboxGroupDeps is the production resolver: the backend's adapters AND the
// resolvers, resolved once per invocation.
//
// It is a variable so a test can stand in the fake set it built rather than
// re-wiring the application; the binary never reassigns it.
var sandboxGroupDeps = openSandboxDeps

// sandboxGroupStream is the command slice's streaming half for one invocation,
// selected from the backend the group opened.
//
// It is a variable for the same reason sandboxGroupDeps is: a test that stands in
// its own Deps must also be able to stand in the streamer, because the stream a
// verb reads (and the exit code it forwards) is that object. The default derives
// it from the lifecycle half's runtime — the fake runtime carries the recorder
// the scripted streamer logs to — so a test that only stubs sandboxGroupDeps
// still gets a working, backend-correct stream.
var sandboxGroupStream = func(backend string, deps *sandbox.Deps) cmdp.ExecStreamer {
	var rec *fake.Recorder
	if rt, ok := deps.Runtime.(*fake.Runtime); ok {
		rec = rt.Rec
	}
	return options.SelectStream(backend, rec, nil)
}

// sandboxGroupRepo is the repo one invocation operates on. It is a variable for
// the same reason: `Repo` is in-process state, and a test must be able to seed the
// repo the verbs read so a workflow is provable in one process.
var sandboxGroupRepo = func() *sandbox.Repo { return sandbox.NewRepo() }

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
	return options.UsageErr(fmt.Errorf(
		"aiboxd sandbox %s does not support -backend=%s: this command group runs in "+
			"process, so the VM it booted would keep running after it exits and no "+
			"later `aiboxd sandbox` invocation could stop it (the sandbox list lives "+
			"only in the process that created it); start the daemon and use the "+
			"daemon verbs instead — `aiboxd create`, `aiboxd run`, `aiboxd exec`, "+
			"`aiboxd stop`, `aiboxd start`, `aiboxd fs` — or use -backend=%s here "+
			"for the in-process flow", verb, options.BackendReal, options.BackendFake))
}

// sandboxCreateHook is the create verb's use-case call. A test replaces it to
// record the CreateCommand the verb submitted without booting a guest.
var sandboxCreateHook = func(deps *sandbox.Deps, cmd sandbox.CreateCommand) (*sandbox.Sandbox, error) {
	return sandbox.NewCreateSandbox(*deps).CreateSandbox(context.Background(), cmd)
}

// sandboxResolvConfPath is which host file the resolver derivation reads. It is a
// package-level FUNC rather than a passed-in string so a test states its host
// without threading a parameter through every caller; production always returns
// the documented default.
var sandboxResolvConfPath = func() string { return options.ResolvConfPathVar }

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
func openSandboxDeps(opts *options.Options) (*sandbox.Deps, error) {
	if opts.Backend() == options.BackendReal {
		if err := opts.RealAssets(); err != nil {
			return nil, err
		}
	}
	policy, err := opts.ResolveGIDPolicy()
	if err != nil {
		return nil, err
	}
	dns, err := opts.DNSServerList(sandboxResolvConfPath())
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
	deps := backend.BuildDeps(a, opts.Backend(), sandboxGroupRepo(), capacity, sandbox.NewMachines(), sandbox.NewLocks())
	return &deps, nil
}

// sandboxGroupDepsFor is the one call site every verb's Deps come from.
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
// -backend=real never reaches this function: newSandboxInvocation refuses it first
// for every verb, so the preflight below is a -backend=fake path.
func sandboxGroupDepsFor(verb string, opts *options.Options, create *options.SandboxCreateOptions) (*sandbox.Deps, error) {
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
func recordOf(sb *sandbox.Sandbox) sandboxRecord {
	ip := ""
	if att := sb.Attachment(); att != nil {
		ip = att.IP()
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
// CREATED IS DELIBERATELY ABSENT: sandbox.Sandbox has no creation timestamp (no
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
func sandboxRow(sb *sandbox.Sandbox, p cliui.Painter) []string {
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
	case sandbox.StateReady.String():
		return p.Green(state)
	case sandbox.StateStopped.String():
		return p.Dim(state)
	case sandbox.StateFailed.String():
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
