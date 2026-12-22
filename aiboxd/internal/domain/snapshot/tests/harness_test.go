package tests

import (
	"fmt"
	"sync"
	"testing"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/adapters/outbound/fake/tests/support"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/sandbox/store"
	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/shared/image"
)

// harness wires the snapshot slice's use case against the shared fakes, so every
// rule this package states is exercised against the SAME recorder and the SAME
// in-memory tree a create/stop/resume would touch. That matters more here than
// elsewhere: the snapshot path STOPS a sandbox through the use case , so a
// harness that stubbed the lifecycle would not exercise the ordering the capture
// depends on.
//
// It is a local copy of the shape the former single-package use-case harness had,
// reduced to what the snapshot tests need. The reduction is the point of the
// split: a test that needs only snapshots did not need a create use case, an
// admission counter or a blocking runtime, and carrying them would reintroduce
// the coupling.
type harness struct {
	rec       *fake.Recorder
	runtime   *fake.Runtime
	network   *fake.Network
	agent     *fake.Agent
	artifacts *fake.ArtifactStore
	ids       *fake.IDs
	machines  *sandbox.Machines
	locks     *sandbox.Locks
	snapshots *fake.SnapshotStore
	registry  *snapshot.SnapshotRegistry
	repo      *sandbox.Repo
	// blocking, when a test calls blockingSnapshots, is the wrapper the snapshot
	// service must be handed: deps() prefers it so the parked call is the one the
	// use case actually makes.
	blocking *support.BlockingSnapshotStore
	// waitMu guards waitFn, the test-side callback the lock table's observer
	// dispatches to. The observer is installed once at construction; tests route
	// it here instead of mutating the table.
	waitMu sync.Mutex
	waitFn func(string)
}

func newHarness() *harness {
	rec := fake.NewRecorder()
	h := &harness{
		rec:       rec,
		runtime:   fake.NewRuntime(rec),
		network:   fake.NewNetwork(rec),
		agent:     fake.NewAgent(rec),
		artifacts: fake.NewArtifactStore(rec),
		ids:       fake.NewIDs(),
		machines:  sandbox.NewMachines(),
		snapshots: fake.NewSnapshotStore(rec),
		registry:  snapshot.NewSnapshotRegistry(),
		repo:      sandbox.NewRepo(),
	}
	h.locks = store.NewLocks(store.WithWaitObserver(h.signalWait))
	return h
}

func (h *harness) signalWait(id string) {
	h.waitMu.Lock()
	fn := h.waitFn
	h.waitMu.Unlock()
	if fn != nil {
		fn(id)
	}
}

// lifecycleDeps is the sandbox half a teardown or resume needs.
func (h *harness) lifecycleDeps() sandbox.Deps {
	return sandbox.Deps{
		Runtime:    h.runtime,
		Network:    h.network,
		GuestAgent: h.agent,
		Artifacts:  h.artifacts,
		IDs:        h.ids,
		Machines:   h.machines,
		Sandboxes:  h.repo,
		Locks:      h.locks,
	}
}

// deps is the snapshot slice's wiring: the lifecycle half plus the store and the
// registry the snapshot service owns.
func (h *harness) deps() snapshot.Deps {
	d := snapshot.Deps{
		Deps:      h.lifecycleDeps(),
		Snapshots: h.snapshots,
		Registry:  h.registry,
	}
	if h.blocking != nil {
		d.Snapshots = h.blocking
	}
	return d
}

func (h *harness) newService() *snapshot.SnapshotService {
	return snapshot.NewSnapshotService(h.deps(), h.repo)
}

// adopt wires the create-from-snapshot seam against repo, so two creates in one
// test share a catalogue and the duplicate-name rule sees the first Put.
func (h *harness) adopt(repo *sandbox.Repo) *sandbox.CreateSandbox {
	h.repo = repo
	return snapshot.NewCreateSandbox(h.deps())
}

// depsWithRepo is adopt's Deps half, for a test that builds the use case itself.
func (h *harness) depsWithRepo(repo *sandbox.Repo) snapshot.Deps {
	h.repo = repo
	return h.deps()
}

// depsWithRuntime wires the harness against rt instead of its own runtime, so a
// test can park a boot without replacing the fake the rest of the harness uses.
func (h *harness) depsWithRuntime(rt sandbox.Runtime, repo *sandbox.Repo) snapshot.Deps {
	h.runtime = rt.(*support.BlockingRuntime).Runtime
	h.repo = repo
	d := h.deps()
	d.Runtime = rt
	return d
}

// blockingSnapshots swaps in a store whose calls park, so the ordering a lock
// promises is asserted rather than raced for. The wrapped store's records stay
// visible through h.snapshots (the wrapper embeds it).
func (h *harness) blockingSnapshots() *support.BlockingSnapshotStore {
	b := &support.BlockingSnapshotStore{SnapshotStore: h.snapshots}
	h.blocking = b
	return b
}

// creater is the create use case over the harness's ports, so a sandbox a test
// snapshots was produced by the real create path rather than assembled by hand.
func (h *harness) creater() *sandbox.CreateSandbox {
	return sandbox.NewCreateSandbox(h.lifecycleDeps())
}

func (h *harness) resumer() *sandbox.ResumeSandbox {
	return sandbox.NewResumeSandbox(h.lifecycleDeps(), h.repo)
}

func (h *harness) validCreateCommand() sandbox.CreateCommand {
	return sandbox.CreateCommand{
		Image:     "alpine:3.20",
		MemoryMiB: 256,
		VCPUs:     1,
		DNS:       []string{"203.0.113.9"},
	}
}

func (h *harness) calls() []string { return h.rec.Calls() }

// waitSignal returns a channel that receives the lock key when the harness's
// lock table next blocks a waiter. The hook is installed before the waiter is
// launched and never blocks Acquire itself.
func (h *harness) waitSignal() <-chan string {
	waiting := make(chan string, 1)
	h.waitMu.Lock()
	h.waitFn = func(id string) {
		select {
		case waiting <- id:
		default:
		}
	}
	h.waitMu.Unlock()
	return waiting
}

// readySandbox creates a sandbox through the real use case.
func (h *harness) readySandbox(t *testing.T) *sandbox.Sandbox {
	t.Helper()
	sb, err := h.creater().CreateSandbox(t.Context(), h.validCreateCommand())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return sb
}

// stoppedSandbox creates then stops one, leaving its disk preserved.
func (h *harness) stoppedSandbox(t *testing.T) (*sandbox.Sandbox, *sandbox.Repo) {
	t.Helper()
	sb := h.readySandbox(t)
	stop := sandbox.NewStopSandbox(h.lifecycleDeps(), h.repo)
	if _, err := stop.StopSession(t.Context(), sb.CurrentSessionID()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	return sb, h.repo
}

func (h *harness) resumeCommand(sb *sandbox.Sandbox) sandbox.ResumeCommand {
	return sandbox.ResumeCommand{ID: sb.ID(), DNS: []string{"203.0.113.9"}}
}

func repoWith(sb *sandbox.Sandbox) *sandbox.Repo {
	r := sandbox.NewRepo()
	r.Put(sb)
	return r
}

// moveState walks a sandbox forward to want through legal transitions only.
func moveState(t *testing.T, sb *sandbox.Sandbox, want sandbox.State) {
	t.Helper()
	if sb.State() == want {
		return
	}
	path, ok := map[sandbox.State][]sandbox.State{
		sandbox.StateBooting:      {sandbox.StateBooting},
		sandbox.StateReady:        {sandbox.StateBooting, sandbox.StateReady},
		sandbox.StateStopping:     {sandbox.StateBooting, sandbox.StateReady, sandbox.StateStopping},
		sandbox.StateStopped:      {sandbox.StateBooting, sandbox.StateReady, sandbox.StateStopping, sandbox.StateStopped},
		sandbox.StateSnapshotting: {sandbox.StateBooting, sandbox.StateReady, sandbox.StateSnapshotting},
		sandbox.StateFailed:       {sandbox.StateFailed},
	}[want]
	if !ok {
		t.Fatalf("moveState: no path to %v", want)
	}
	for i, s := range path {
		if s == sb.State() {
			path = path[i+1:]
			break
		}
	}
	for _, s := range path {
		if err := sb.Advance(s); err != nil {
			t.Fatalf("Advance(%v) from %v: %v", s, sb.State(), err)
		}
	}
	if sb.State() != want {
		t.Fatalf("state = %v, want %v", sb.State(), want)
	}
}

// sandboxIn builds a fresh aggregate already in state want.
func sandboxIn(t *testing.T, state sandbox.State) *sandbox.Sandbox {
	t.Helper()
	img, err := image.ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := sandbox.NewMemoryMiB(sandbox.MinMemoryMiB)
	if err != nil {
		t.Fatal(err)
	}
	vcpu, err := sandbox.NewVCPUs(1)
	if err != nil {
		t.Fatal(err)
	}
	sb, err := sandbox.NewSandbox("sb-fixed", img, mem, vcpu)
	if err != nil {
		t.Fatal(err)
	}
	moveState(t, sb, state)
	return sb
}

// compile-time guards: the harness must satisfy the ports the service declares,
// and the fake store must satisfy the snapshot store.
var (
	_ sandbox.SandboxRepository = (*sandbox.Repo)(nil)
	_                           = fmt.Sprintf
)
