package tests

import (
	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"testing"

	cmdp "aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
)

// TestRunSharesOneHandleAndLockTableAcrossTheSlices pins the composition root's
// shared state against the failure the conformance driver found: a create recorded
// its machine handle in ONE sandbox.Machines, and the exec and stop paths options.ResolveConfig
// it in another. Every verb after the create answered 409 "machine not found" while
// create itself reported success — the daemon booted a VM nobody could reach.
//
// The cause is structural, not a slip: the sandbox, command and snapshot wirings
// are built by three separate constructors, and the convenience form of each
// (BuildDeps) MINTS a fresh Machines and Locks. Three calls, three tables. So this
// test wires the way run() does and then asserts the tables are shared by IDENTITY —
// a wiring that happened to work because two of three were equal by value would
// still be the bug.
//
// What it proves: the wiring run() performs produces one handle table and one lock
// table across the slices. What it does NOT prove: that run() calls these with the
// same values — that is the parameter threading in run itself, and this test fails
// if the parameters are dropped.
func TestRunSharesOneHandleAndLockTableAcrossTheSlices(t *testing.T) {
	a := fakeAdapters()
	repo := sandbox.NewRepo()

	// The composition root's ONE table of each, exactly as run builds them.
	machines := sandbox.NewMachines()
	locks := sandbox.NewLocks()

	deps := backend.BuildDeps(a, options.BackendFake, repo, 0, machines, locks)
	cmdDeps := backend.BuildCommandDeps(a, options.BackendFake, repo, 0, machines, locks)
	snapDeps := backend.BuildSnapshotDeps(a, options.BackendFake, repo, 0, machines, locks)

	if deps.Machines != cmdDeps.Machines || deps.Machines != snapDeps.Machines {
		t.Fatal("the slices were wired with different Machines tables: a create's handle would be " +
			"recorded in one and looked up in another, so exec, stop and snapshot answer " +
			"\"machine not found\" for a sandbox that booted fine")
	}
	if deps.Locks != cmdDeps.Locks || deps.Locks != snapDeps.Locks {
		t.Fatal("the slices were wired with different Locks tables: the verbs would serialize on " +
			"different locks and stop, snapshot and resume could run against one sandbox at once")
	}

	// And the identity is the caller's, not merely self-consistent: a BuildDeps that
	// minted its own pair would satisfy the comparisons above if every slice
	// happened to mint the same one, which it cannot — so this is the assertion
	// that the parameters are actually threaded through.
	if deps.Machines != machines {
		t.Fatal("BuildDeps did not use the Machines it was given: it minted its own table, and " +
			"run's shared state is a different one")
	}
	if deps.Locks != locks {
		t.Fatal("BuildDeps did not use the Locks it was given: it minted its own table")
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
}
