package tests

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/adapters/outbound/fake"
	faketestsupport "aiboxd/internal/adapters/outbound/fake/tests/support"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/sandbox/store"
	"aiboxd/internal/shared/image"
)

// support is the shared harness the lifecycle behaviour tests run on.
//
// It is the shape the former single-package use-case harness had, re-pointed at
// the slices: the lifecycle ports now live in internal/domain/sandbox, so a test that
// drove a use case through the old ports package drives the SAME use case
// through sandbox.Deps. Nothing else changed — the fakes, the recorder, the call
// labels and the assertion vocabulary are identical, which is what lets the tests
// move without being rewritten into tests of something else.
//
// # Why one harness for every file
//
// The original create_test.go owned it and ~35 files used it. A per-file copy
// would be ~35 copies of the same wiring, each free to drift, and the drift would
// be invisible because every copy passes on its own. So it lives here, once, and
// the files that need it embed it.
//
// Every port is wired for every test, including the ones a particular test does
// not use: sandbox.Deps.Validate refuses nil, so a harness that left one out could not
// build a use case at all, and a test that swaps one (the registry, a blocking
// store) wants the swap to be the only difference.
type support struct {
	rec       *fake.Recorder
	runtime   *fake.Runtime
	network   *fake.Network
	agent     *fake.Agent
	stream    *fake.Streamer
	artifacts *fake.ArtifactStore
	ids       *fake.IDs
	machines  *sandbox.Machines
	locks     *sandbox.Locks
	// snapshots is the explicit-snapshot store. The registry is the snapshot
	// slice's, so a lifecycle test that does not need one simply does not set it;
	// a test that does wires it itself.
	snapshots *fake.SnapshotStore
	// blockingStore, when set by a test, is the store sandbox.Deps.Snapshots must hand
	// the use cases: the wrapper parks a store call so the ordering a lock
	// promises can be asserted rather than raced for.
	blockingStore *faketestsupport.BlockingSnapshotStore
	// repo is the catalogue the use cases write to when a test supplies none, so
	// an admission read and a Put see the same map.
	repo *sandbox.Repo
	// uc is the create use case. Most tests use creater(), which rebuilds it from
	// the current deps; a test that swaps a port sets uc explicitly so the
	// assertion runs against the use case built from the swapped wiring.
	uc *sandbox.CreateSandbox
	// fixedRepo stands in for the catalogue in the handful of tests that want a
	// stated admission count with no store behind it. It is nil for every other
	// test, and counter() only returns it when repo is nil too.
	fixedRepo sandbox.SandboxRepository
	// logf collects what the use cases log (the stop path's non-fatal sync
	// failure). A nil field is the production "no logger", so a test that does
	// not care reads nil rather than a default.
	logf func(format string, args ...any)
	// logs is what logf was called with, appended under the same lock, so a test
	// asserting the non-fatal sync log does not race a stop goroutine.
	logs []string
	// waitMu guards waitFn, the test-side callback the lock table's observer
	// dispatches to. The observer is installed once at construction; tests route
	// it here instead of mutating the table.
	waitMu sync.Mutex
	waitFn func(string)
}

func newSupport() *support {
	rec := fake.NewRecorder()
	h := &support{
		rec:       rec,
		runtime:   fake.NewRuntime(rec),
		network:   fake.NewNetwork(rec),
		agent:     fake.NewAgent(rec),
		stream:    fake.NewStreamer(rec),
		artifacts: fake.NewArtifactStore(rec),
		ids:       fake.NewIDs(),
		machines:  sandbox.NewMachines(),
		snapshots: fake.NewSnapshotStore(rec),
		repo:      sandbox.NewRepo(),
	}
	h.locks = store.NewLocks(store.WithWaitObserver(h.signalWait))
	// The logger appends to the harness's own log under the recorder's mutex: one
	// lock for both logs, since a stop goroutine may write while the test reads. A
	// test that wants silence simply never reads logLines.
	h.logf = func(format string, args ...any) {
		h.rec.RecordInto(fmt.Sprintf(format, args...), &h.logs)
	}
	return h
}

func (h *support) signalWait(id string) {
	h.waitMu.Lock()
	fn := h.waitFn
	h.waitMu.Unlock()
	if fn != nil {
		fn(id)
	}
}

func (h *support) onWait(fn func(string)) {
	h.waitMu.Lock()
	h.waitFn = fn
	h.waitMu.Unlock()
}

// deps returns the wiring shared by every use case under test, so they all
// exercise the same fakes and recorder.
func (h *support) deps() sandbox.Deps {
	return sandbox.Deps{
		Runtime:    h.runtime,
		Network:    h.network,
		GuestAgent: h.agent,
		Artifacts:  h.artifacts,
		IDs:        h.ids,
		Machines:   h.machines,
		// The counter is wired and the limit is left UNCONFIGURED, which is the
		// default every test that is not about capacity must see: this harness is
		// shared, so a limit here would silently make unrelated creates refuse.
		//
		// It is the harness's sandbox.Repo when a test has not replaced it, so a create
		// that Puts its sandbox is counted: a counter that never moved would make
		// the duplicate-name rule look satisfied by a store that held nothing.
		Sandboxes: h.counter(),
		Locks:     h.locks,
		Logf:      h.logf,
	}
}

// counter is the admission counter the create path reads. The catalogue itself
// is the counter when one is wired: sandbox.Repo answers Live() as well as Get
// and Put, so a create that stores its sandbox is counted by the same map. A
// harness with no repo counts nothing.
func (h *support) counter() sandbox.SandboxRepository {
	if h.repo != nil {
		return h.repo
	}
	return h.fixedRepo
}

// depsWithRepo wires the harness against repo instead of its own catalogue, so a
// test that needs the create's Put visible to a later use case gets one map.
func (h *support) depsWithRepo(repo *sandbox.Repo) sandbox.Deps {
	h.repo = repo
	return h.deps()
}

// depsWithRuntime wires the harness against rt instead of its own runtime, so a
// test can park a boot without replacing the fake the rest of the harness uses.
func (h *support) depsWithRuntime(rt sandbox.Runtime, repo *sandbox.Repo) sandbox.Deps {
	h.runtime = rt.(*faketestsupport.BlockingRuntime).Runtime
	h.repo = repo
	d := h.deps()
	d.Runtime = rt
	return d
}

// logLines returns what the use cases logged through sandbox.Deps.Logf, in order.
func (h *support) logLines() []string {
	return h.rec.Locked(h.logs)
}

func (h *support) calls() []string { return h.rec.Calls() }

// fakeCounter is the harness's stand-in catalogue: a settable count, so a test
// that cares about the number states it instead of creating n sandboxes through
// the fakes. It also satisfies SandboxRepository, because that is the port the
// create path takes — a counter alone would not be admissible wiring.
//
// Immutable otherwise: no create in this package increments it, so a test sees
// exactly the count it stated.
type fakeCounter struct{ live int }

func (c *fakeCounter) Live() int { return c.live }

func (c *fakeCounter) Get(string) (*sandbox.Sandbox, error) {
	return nil, sandbox.ErrSandboxNotFound
}

func (c *fakeCounter) Put(*sandbox.Sandbox) {}

func (c *fakeCounter) Delete(string) error { return sandbox.ErrSandboxNotFound }

func (c *fakeCounter) IDs() []string { return nil }

// cmdDeps is the command slice's sandbox.Deps over the same fakes: the lifecycle ports
// embedded, plus the streamer and the guest agent the command verbs reach.
func (h *support) cmdDeps() command.Deps {
	return command.Deps{Deps: h.deps(), Stream: h.stream, Control: h.agent}
}

// creater is the create use case over the harness's ports.
//
// It returns uc when a test has set one, so a test that swapped a port and built
// its own use case does not silently run against the harness's default wiring.
func (h *support) creater() *sandbox.CreateSandbox {
	if h.uc != nil {
		return h.uc
	}
	return sandbox.NewCreateSandbox(h.deps())
}

// resumer is the resume use case over the harness's ports and repo.
func (h *support) resumer(repo *sandbox.Repo) *sandbox.ResumeSandbox {
	return sandbox.NewResumeSandbox(h.depsWithRepo(repo), repo)
}

// stopper is the stop use case over the harness's ports and repo.
func (h *support) stopper(repo *sandbox.Repo) *sandbox.StopSandbox {
	return sandbox.NewStopSandbox(h.depsWithRepo(repo), repo)
}

// forker is the fork use case over the harness's ports and repo.
func (h *support) forker(repo *sandbox.Repo) *sandbox.ForkSandbox {
	return sandbox.NewForkSandbox(h.depsWithRepo(repo), repo)
}

// readySandbox creates a sandbox through the real create path and returns the
// aggregate, so a test that stops or resumes one starts from what the use case
// actually built rather than from one assembled by hand.
func (h *support) readySandbox(t *testing.T) *sandbox.Sandbox {
	t.Helper()
	sb, err := h.creater().CreateSandbox(t.Context(), validCreateCommand())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	return sb
}

// repoWith is a catalogue holding exactly sb.
func repoWith(sb *sandbox.Sandbox) *sandbox.Repo {
	r := sandbox.NewRepo()
	r.Put(sb)
	return r
}

// moveState walks a sandbox forward to want through legal transitions only.
//
// A sandbox handed in may already be Ready (the snapshot tests take one from the
// real create), so the path is trimmed to the states that lie AFTER the current
// one: a Ready sandbox does not re-enter Booting, and a Stopping one does not
// either. States Create never produces on its own (Pending) come from sandboxIn,
// which starts from a fresh aggregate rather than walking one backwards.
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
	// START FROM THE SANDBOX'S OWN STATE: a sandbox handed in Ready is past
	// Booting, and re-entering it is illegal, so the path is trimmed to the
	// states that lie after the current one.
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

// sandboxIn builds a fresh aggregate already in state want, so tests can cover
// states that Create never produces on its own (Pending, Booting) and states
// behind an already-created sandbox.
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

// mustTime is a fixed timestamp every settle test states explicitly, so an
// assertion on SnapshottedAt compares values rather than racing the clock.
func mustTime(t *testing.T) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, "2024-01-02T03:04:05Z")
	if err != nil {
		t.Fatalf("time.Parse: %v", err)
	}
	return at
}

// locksHeld is how many entries the harness's lock table currently holds, which
// is how a test asserts that a create released the lock it took.
func (h *support) locksHeld() int { return h.locks.Held() }

// waitSignal returns a channel that receives the lock key when the harness's
// lock table next blocks a waiter. The hook is installed before the waiter is
// launched and never blocks Acquire itself.
func (h *support) waitSignal() <-chan string {
	waiting := make(chan string, 1)
	h.onWait(func(id string) {
		select {
		case waiting <- id:
		default:
		}
	})
	return waiting
}

// deadlineContext is a context whose Done channel the test closes, reporting
// DeadlineExceeded so a waiter-cancellation test keeps its deadline assertion
// without a wall-clock deadline.
type deadlineContext struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func newDeadlineContext() *deadlineContext {
	return &deadlineContext{Context: context.Background(), done: make(chan struct{})}
}

func (c *deadlineContext) Done() <-chan struct{} { return c.done }

func (c *deadlineContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (c *deadlineContext) cancel() { c.once.Do(func() { close(c.done) }) }

// validCreateCommand is the command every create test starts from.
func validCreateCommand() sandbox.CreateCommand {
	return sandbox.CreateCommand{
		Image:     "alpine:3.20",
		MemoryMiB: 256,
		VCPUs:     1,
		// A resolver is REQUIRED by the use case (a guest with none fails every
		// name lookup), so the shared valid command carries one. The value is a
		// documentation address: the fakes only record it.
		DNS: []string{"203.0.113.9"},
	}
}

// Compile-time guards: the harness must produce a sandbox.Deps the use cases accept, and
// each fake must satisfy the port it stands in for. A signature change in the
// slice would break these first, in one place, rather than in every test.
var (
	_ sandbox.SandboxRepository = (*sandbox.Repo)(nil)
	_ sandbox.SandboxRepository = (*fakeCounter)(nil)
	_ sandbox.Runtime           = (*fake.Runtime)(nil)
	_ sandbox.Network           = (*fake.Network)(nil)
	_ sandbox.GuestAgent        = (*fake.Agent)(nil)
	_ sandbox.ArtifactStore     = (*fake.ArtifactStore)(nil)
	_ sandbox.IDGenerator       = (*fake.IDs)(nil)
)
