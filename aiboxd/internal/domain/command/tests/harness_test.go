package tests

import (
	"testing"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
)

// harness wires the command slice's verbs against the shared fakes. It is local
// to this package and reduced to what a command needs: no snapshot store, no
// admission counter. The reduction is the split's point — a test that runs a
// command did not need either, and carrying them would reintroduce the god-Deps
// the split exists to delete.
type harness struct {
	rec       *fake.Recorder
	runtime   *fake.Runtime
	network   *fake.Network
	agent     *fake.Agent
	stream    *fake.Streamer
	artifacts *fake.ArtifactStore
	ids       *fake.IDs
	machines  *sandbox.Machines
	locks     *sandbox.Locks
	repo      *sandbox.Repo
}

func newHarness() *harness {
	rec := fake.NewRecorder()
	return &harness{
		rec:       rec,
		runtime:   fake.NewRuntime(rec),
		network:   fake.NewNetwork(rec),
		agent:     fake.NewAgent(rec),
		stream:    fake.NewStreamer(rec),
		artifacts: fake.NewArtifactStore(rec),
		ids:       fake.NewIDs(),
		machines:  sandbox.NewMachines(),
		locks:     sandbox.NewLocks(),
		repo:      sandbox.NewRepo(),
	}
}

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

func (h *harness) deps() command.Deps {
	return command.Deps{
		Deps:             h.lifecycleDeps(),
		Stream:           h.stream,
		Control:          h.agent,
		ProcessSignaller: h.agent,
	}
}

func (h *harness) creater() *sandbox.CreateSandbox {
	return sandbox.NewCreateSandbox(h.lifecycleDeps())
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

func (h *harness) readySandbox(t *testing.T) *sandbox.Sandbox {
	t.Helper()
	sb, err := h.creater().CreateSandbox(t.Context(), h.validCreateCommand())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	h.repo.Put(sb)
	return sb
}

func (h *harness) stoppedSandbox(t *testing.T) (*sandbox.Sandbox, *sandbox.Repo) {
	t.Helper()
	sb := h.readySandbox(t)
	stop := sandbox.NewStopSandbox(h.lifecycleDeps(), h.repo)
	if _, err := stop.StopSession(t.Context(), sb.CurrentSessionID()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	return sb, h.repo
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
