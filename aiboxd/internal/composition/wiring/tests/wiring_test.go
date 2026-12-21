package tests

import (
	"context"
	"testing"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/composition/wiring"
	cmdp "aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// fakeAdapters is the fake backend's port set, built here rather than borrowed
// from the command surface: this package must be testable on its own.
func fakeAdapters() wiring.Adapters {
	rec := fake.NewRecorder()
	return wiring.Adapters{
		Runtime:   fake.NewRuntime(rec),
		Network:   fake.NewNetwork(rec),
		Store:     fake.NewArtifactStore(rec),
		Agent:     fake.NewAgent(rec),
		Snapshots: fake.NewSnapshotStore(rec),
	}
}

// TestRunSharesOneHandleAndLockTableAcrossTheSlices pins the composition root's
// shared state against the failure the conformance driver found: a create recorded
// its machine handle in ONE sandbox.Machines, and the exec and stop paths resolved
// it in another. Every verb after the create answered 409 "machine not found" while
// create itself reported success — the daemon booted a VM nobody could reach.
//
// The cause is structural, not a slip: the sandbox, command and snapshot wirings
// are built by three separate constructors, and the convenience form of each
// MINTS a fresh Machines and Locks. Three calls, three tables. So this test wires
// the way the composition root does — via ONE SharedState — and then asserts the
// tables are shared by IDENTITY: a wiring that happened to work because two of
// three were equal by value would still be the bug.
func TestRunSharesOneHandleAndLockTableAcrossTheSlices(t *testing.T) {
	a := fakeAdapters()
	repo := sandbox.NewRepo()
	shared := wiring.NewSharedState(repo, 0)

	deps := wiring.Deps(a, shared)
	cmdDeps := wiring.CommandDeps(a, "fake", shared)
	snapDeps := wiring.SnapshotDeps(a, "fake", shared)

	if deps.Machines != cmdDeps.Machines || deps.Machines != snapDeps.Machines {
		t.Fatal("the slices were wired with different Machines tables: a create's handle would be " +
			"recorded in one and looked up in another, so exec, stop and snapshot answer " +
			"\"machine not found\" for a sandbox that booted fine")
	}
	if deps.Locks != cmdDeps.Locks || deps.Locks != snapDeps.Locks {
		t.Fatal("the slices were wired with different Locks tables: the verbs would serialize on " +
			"different locks and stop, snapshot and resume could run against one sandbox at once")
	}

	// And the identity is the caller's, not merely self-consistent: a builder that
	// minted its own pair would satisfy the comparisons above only if every slice
	// happened to mint the same one, which it cannot — so this is the assertion
	// that the shared state is actually threaded through.
	if deps.Machines != shared.Machines {
		t.Fatal("Deps did not use the Machines it was given: it minted its own table")
	}
	if deps.Locks != shared.Locks {
		t.Fatal("Deps did not use the Locks it was given: it minted its own table")
	}

	// The end-to-end shape of the same defect, so the test fails for the reason the
	// daemon did rather than only on a pointer comparison: create through one wiring,
	// then exec and stop through another built the same way, and both must resolve
	// the handle the create recorded.
	if _, err := sandbox.NewCreateSandbox(deps).CreateSandbox(context.Background(), sandbox.CreateCommand{
		Image:     "alpine:3.20",
		MemoryMiB: 256,
		VCPUs:     1,
		DNS:       []string{"203.0.113.9"},
	}); err != nil {
		t.Fatalf("create: %v", err)
	}
	ids := repo.IDs()
	if len(ids) != 1 {
		t.Fatalf("repo holds %d sandboxes, want 1", len(ids))
	}
	sb, err := repo.Get(ids[0])
	if err != nil {
		t.Fatalf("repo.Get: %v", err)
	}
	if ref := sb.MachineRef(); ref == 0 {
		t.Fatal("the create recorded no machine ref")
	} else if _, err := cmdDeps.Machines.Get(ref); err != nil {
		t.Fatalf("the command wiring cannot resolve the handle the create recorded: %v; this is the "+
			"409 \"machine not found\" the conformance driver reported", err)
	}

	if _, err := cmdp.NewRunCommand(cmdDeps, repo).RunCommand(context.Background(), sb.ID(), cmdp.Command{Path: "/bin/true"}); err != nil {
		t.Fatalf("RunCommand after a create through the shared wiring: %v", err)
	}
	if err := sandbox.NewStopSandbox(deps, repo).StopSandbox(context.Background(), sb.ID()); err != nil {
		t.Fatalf("StopSandbox after a create through the shared wiring: %v", err)
	}

	t.Run("production ids are random and valid", func(t *testing.T) {
		g := wiring.NewRandomIDs()
		id := g.NewID()
		id2 := g.NewID()
		if err := sandbox.ValidateSandboxID(id); err != nil {
			t.Errorf("NewID() = %q: %v", id, err)
		}
		if id == id2 {
			t.Errorf("NewID() returned %q twice; production ids must not repeat", id)
		}
		if len(id) > 32 {
			t.Errorf("len(NewID()) = %d; want <= 32", len(id))
		}
		snap := g.NewSnapshotID()
		if err := kernel.ValidateSnapshotID(snap); err != nil {
			t.Errorf("NewSnapshotID() = %q: %v", snap, err)
		}
		if snap == id {
			t.Errorf("NewSnapshotID() = %q equals NewID(); snapshot and sandbox namespaces must differ", snap)
		}

		repo := sandbox.NewRepo()
		shared := wiring.NewSharedState(repo, 0)
		a := fakeAdapters()
		a.IDs = wiring.NewRandomIDs()
		d := wiring.Deps(a, shared)
		if d.IDs == nil {
			t.Fatal("Deps dropped the adapter set's ID generator")
		}
		if _, isFake := d.IDs.(*fake.IDs); isFake {
			t.Fatal("Deps used the fake IDs despite Adapters.IDs being set")
		}
		fallback := wiring.Deps(fakeAdapters(), wiring.NewSharedState(repo, 0))
		if _, isFake := fallback.IDs.(*fake.IDs); !isFake {
			t.Fatal("Deps did not fall back to fake.NewIDs() when Adapters.IDs is nil")
		}
	})
}

// TestSelectStreamNeverServesTheFakeUnderTheRealBackend is the false-success
// guard: a scripted streamer under -backend=real would report "hello\n"/exit 0
// for a command that never ran on a VM.
func TestSelectStreamNeverServesTheFakeUnderTheRealBackend(t *testing.T) {
	real := fake.NewStreamer(fake.NewRecorder())
	if got := wiring.SelectStream(wiring.BackendReal, nil, real); got != cmdp.ExecStreamer(real) {
		t.Fatalf("wiring.SelectStream(%q) returned the fake, not the real agent: a real VM's command "+
			"would report the script", wiring.BackendReal)
	}
	rec := fake.NewRecorder()
	if got := wiring.SelectStream("fake", rec, nil); got == nil {
		t.Fatal("wiring.SelectStream(fake) returned nil: the fake backend would have no streamer")
	}
}
