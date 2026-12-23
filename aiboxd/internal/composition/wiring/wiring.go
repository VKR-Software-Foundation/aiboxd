package wiring

import (
	"aiboxd/internal/adapters/outbound/fake"
	cmdp "aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
	"aiboxd/internal/shared/kernel"
)

// This file is the COMPOSITION ROOT's wiring: the one place that says which
// concrete adapter fills each port and hands the same state to every slice.
//
// IT EXISTS BECAUSE THE STATE IS SHARED. The sandbox, command and snapshot
// slices each take a sandbox.Deps-shaped set of ports, and the convenience form
// of each constructor mints its own handle and lock tables. Wiring them with
// three separate constructors therefore produced three tables, and the failure
// was the one the conformance driver found: a create recorded its machine handle
// in one table and exec and stop resolved it in another, so every verb after the
// create answered "machine not found" for a sandbox that had booted fine.
//
// The fix is structural rather than a call-site patch: the tables are built ONCE
// here and threaded through every builder below, so there is no spelling of the
// wiring that can produce two of them.

// Adapters are the ports one backend wires, before they are assembled into
// sandbox.Deps.
//
// THE BACKEND SWITCH LIVES WITH THE CONSTRUCTION (Open, in open.go),
// not here: this type only names the ports, so a second consumer of the backend
// choice still cannot copy a switch.
type Adapters struct {
	Runtime   sandbox.Runtime
	Network   sandbox.Network
	Store     sandbox.ArtifactStore
	Agent     cmdp.GuestAgent
	Snapshots snapshot.SnapshotStore
	// StreamAgent is the same real agent under its OTHER port, nil for the fake.
	// The stream is always selected by backend, never from this field's
	// presence: a fake backend handed a real agent still gets the scripted
	// double.
	StreamAgent cmdp.ExecStreamer
	// IDs is set by Open/RealAdapters; nil means a test literal and Deps falls
	// back to fake.NewIDs() so existing fake-path assertions keep sb-1/snap-1.
	IDs sandbox.IDGenerator
}

// Recorder is the shared fake recorder, or nil for a backend that has no fakes.
//
// It is read off the RUNTIME rather than carried beside it, so there is one
// recorder per fake backend by construction: the network, artifact and agent
// doubles a fake adapter set is built with all append to the runtime's. A nil
// result is what SelectStream expects for the real backend, where no fake exists
// and the scripted streamer is never selected.
func (a Adapters) Recorder() *fake.Recorder {
	if rt, ok := a.Runtime.(*fake.Runtime); ok {
		return rt.Rec
	}
	return nil
}

// CallLog is the fake backend's recorded call labels. The real backend has no
// recorder, so Adapters.CallLog returns nil there.
type CallLog interface{ Calls() []string }

func (a Adapters) CallLog() CallLog {
	if r := a.Recorder(); r != nil {
		return r
	}
	return nil
}

// SharedState is the process's ONE handle table and ONE lock table, plus the
// repository and capacity the admission rule reads.
//
// It is a struct rather than four parameters so a new builder cannot forget one:
// the composition root builds it once and every slice's wiring takes it whole.
type SharedState struct {
	Sandboxes sandbox.SandboxRepository
	Capacity  sandbox.MaxSandboxes
	Machines  *sandbox.Machines
	Locks     *sandbox.Locks
}

// NewSharedState mints the tables. Test seam: the wiring tests build a
// SharedState through it to assert the slices share one handle and lock table by
// identity; production wiring builds SharedState directly with the process's
// tables.
func NewSharedState(sandboxes sandbox.SandboxRepository, capacity sandbox.MaxSandboxes) SharedState {
	return SharedState{
		Sandboxes: sandboxes,
		Capacity:  capacity,
		Machines:  sandbox.NewMachines(),
		Locks:     sandbox.NewLocks(),
	}
}

// Deps is the lifecycle slice's wiring.
func Deps(a Adapters, s SharedState) sandbox.Deps {
	ids := a.IDs
	if ids == nil {
		ids = fake.NewIDs()
	}
	return sandbox.Deps{
		Runtime:    a.Runtime,
		Network:    a.Network,
		GuestAgent: a.Agent,
		Artifacts:  a.Store,
		IDs:        ids,
		Machines:   s.Machines,
		Locks:      s.Locks,
		Sandboxes:  s.Sandboxes,
		Capacity:   s.Capacity,
	}
}

// CommandDeps is the command slice's wiring: the lifecycle half plus the two
// halves of the guest channel its verbs need.
//
// It EMBEDS the sandbox Deps rather than restating it, so the ports a create and
// a command share are the same values — a second Machines or Locks would address
// a different table and the state checks would disagree. GuestAgent (lifecycle)
// and Control (Exec) are the same a.Agent value, which is what command.Deps
// requires.
func CommandDeps(a Adapters, backend string, s SharedState) cmdp.Deps {
	return cmdp.Deps{
		Deps:             Deps(a, s),
		Control:          a.Agent,
		Stream:           SelectStream(backend, a.Recorder(), a.StreamAgent),
		ProcessSignaller: Signaller(backend, a.Agent),
	}
}

// SnapshotDeps is the snapshot slice's wiring: the lifecycle half plus the
// explicit-snapshot store and its registry.
//
// The registry is per WIRING, not per request: it is the in-process record of
// which snapshots exist, and a use case that minted its own would not see what
// the snapshot service stored. The store comes from the adapter set, so the two
// backends differ in the tree behind it and nowhere else.
func SnapshotDeps(a Adapters, backend string, s SharedState) snapshot.Deps {
	return snapshot.Deps{
		Deps:      Deps(a, s),
		Snapshots: a.Snapshots,
		Registry:  snapshot.NewSnapshotRegistry(),
	}
}

// BackendReal is the backend name that selects the host adapters; every other
// value is the fake. It is stated in the shared kernel leaf so options/model and
// this composition root share one spelling without options importing wiring.
const (
	BackendReal = kernel.BackendReal
	BackendFake = kernel.BackendFake
)

// FileSystem selects the cmdp.GuestAgent for the chosen backend: the real
// backend hands the guest agent to SetFileSystem; the fake has no guest.
func FileSystem(backend string, agent cmdp.GuestAgent) cmdp.GuestAgent {
	if backend != BackendReal {
		return nil
	}
	return agent
}

// StdinWriter selects the cmdp.StdinWriter for the backend, or nil when the
// backend has no guest.
func StdinWriter(backend string, agent cmdp.GuestAgent) cmdp.StdinWriter {
	if backend != BackendReal {
		return nil
	}
	w, ok := agent.(cmdp.StdinWriter)
	if !ok {
		return nil
	}
	return w
}

// Signaller selects the cmdp.ProcessSignaller for the backend, or nil when the
// backend has no guest. Mirrors StdinWriter: the real backend hands the guest
// agent to the kill route; the fake leaves it unset so the route answers a typed
// 501 instead of pretending to signal a process that does not exist.
func Signaller(backend string, agent cmdp.GuestAgent) cmdp.ProcessSignaller {
	if backend != BackendReal {
		return nil
	}
	s, ok := agent.(cmdp.ProcessSignaller)
	if !ok {
		return nil
	}
	return s
}

// SelectStreamFor derives the streamer from a lifecycle Deps.Runtime value.
// It exists so callers that only hold sandbox.Deps (sandboxverbs/deps) do
// not name the fake runtime type.
func SelectStreamFor(backend string, runtime any) cmdp.ExecStreamer {
	var rec *fake.Recorder
	if rt, ok := runtime.(*fake.Runtime); ok {
		rec = rt.Rec
	}
	return SelectStream(backend, rec, nil)
}

// SelectStream picks the cmdp.ExecStreamer for the chosen backend, for the same
// reason the other four ports are selected in one switch.
//
// THE DEFECT THIS EXISTS TO PREVENT: Deps.Stream used to be
// NewScriptedStreamer(rec) unconditionally. That is a scripted double — it never
// looks at the command and answers "hello\n"/exit 0 then exit 7 — so under
// -backend=real a command in a real Firecracker VM would report the script and
// look like success. A false success is worse than a failure: it makes any "the
// real backend works" claim through this binary false while appearing to confirm
// it.
//
// realAgent may be nil only for the fake backend, where the scripted double is
// the correct answer and the real adapter is never constructed.
func SelectStream(backend string, rec *fake.Recorder, realAgent cmdp.ExecStreamer) cmdp.ExecStreamer {
	if backend == BackendReal {
		// The same object the agent port uses: kata.Agent implements both Exec
		// and Start, so one dialler and one exec counter serve the buffered and
		// the streamed paths.
		return realAgent
	}
	return NewScriptedStreamer(rec)
}

// NewScriptedStreamer is the fake backend's streamer: a queue of two steps, so a
// sequential driver observes a success and then a non-zero exit.
//
// A third Start repeats the last step, so a driver that runs more commands than
// are scripted still terminates with a non-zero code rather than hanging.
//
// The step content is NOT keyed by command name on purpose. A name-keyed map
// would need an entry for every command a driver might send and would silently
// fall back to some default for the rest; a queue is deterministic for the
// sequential driver this binary is proven against, and it teaches the fake
// nothing about shell syntax.
func NewScriptedStreamer(rec *fake.Recorder) *fake.Streamer {
	s := fake.NewStreamer(rec)
	s.SetScript([]fake.Step{
		{Stdout: []byte("hello\n"), ExitCode: 0},
		{ExitCode: 7},
	})
	return s
}
