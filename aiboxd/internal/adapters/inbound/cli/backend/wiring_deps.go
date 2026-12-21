package backend

import (
	"aiboxd/internal/composition/wiring"
	cmdp "aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/snapshot"
)

// This file is the WIRING the CLI hands to the composition root: buildDeps and
// its two narrower siblings, plus the adapters->wiring conversion.
//
// It is separate from cli/main.go because it is the only place that names both the
// fake recorder and the real adapter set, and the shared-state identity it must
// preserve is easier to check when nothing else is in the file.

// buildDeps assembles the wired Deps for the chosen backend.
//
// It is a function rather than a literal inside run so the WIRING can be
// asserted without serving or creating anything: a mutation that selects the
// right streamer and then overwrites Deps.Stream with the fake would pass every
// SelectStream test, and that is precisely the bug this change exists to fix.
//
// The two backends get DIFFERENT Stream values, and that is the point. The fake
// gets a scripted double: one running command that writes "hello\n" and exits 0,
// then a second that writes nothing and exits 7. It does not read the command
// string — it does not know `echo` from `sh -c 'exit 7'` — it just hands out the
// next step, which is enough for the conformance driver to observe both a zero
// and a non-zero exit through the real SDK. Anything the driver runs past the
// second step repeats the last one (7).
//
// The real backend gets the kata agent, because a guest command must report the
// GUEST's output and exit code (see wiring.SelectStream). Stream is the incremental
// sibling of Agent: the command route reads output as it arrives, which Exec
// cannot do because it returns one []byte at exit.
//
// sandboxes is the repo THIS wiring's use cases write to, and it is a parameter
// rather than something buildDeps constructs so the two cannot diverge: the
// admission limit is counted from the same map the creates mutate, and a second
// Repo would report zero live sandboxes forever and silently defeat
// -max-sandboxes. Every caller therefore creates the repo first.
//
// capacity is the operator's -max-sandboxes as already parsed. It is a PARAMETER for
// the same reason: the daemon and the `sandbox` group must enforce the number from
// the ONE options struct they parsed, not a second read of the flag that could
// disagree with the report.
// It is the composition root's ONE wiring, so it names both halves of the guest
// channel from the one adapter: GuestAgent (lifecycle) and Control (Exec) are the
// same a.agent value, which is what Deps.Control's comment requires.
//
// machines and locks are the process's ONE handle table and ONE lock table, passed
// in for the same reason sandboxes is: a create records the handle it booted in
// Machines and every later verb resolves it there, so a wiring that minted its own
// would create happily and then answer "machine not found" to exec, stop and
// snapshot. The lock table is the same argument — the verbs serialize on it.
func BuildDeps(a Adapters, backend string, sandboxes sandbox.SandboxRepository, capacity sandbox.MaxSandboxes, machines *sandbox.Machines, locks *sandbox.Locks) sandbox.Deps {
	return wiring.Deps(a, wiring.SharedState{
		Sandboxes: sandboxes,
		Capacity:  capacity,
		Machines:  machines,
		Locks:     locks,
	})
}

// buildCommandDeps is the command slice's wiring: the lifecycle half plus the
// two halves of the guest channel its verbs need.
//
// It EMBEDS the sandbox Deps rather than restating it, so the ports a create and
// a command share are the same values — a second Machines or Locks would address
// a different table and the state checks would disagree.
//
// It is the composition root's ONE wiring, so it names both halves of the guest
// channel from the one adapter: GuestAgent (lifecycle) and Control (Exec) are the
// same a.agent value, which is what Deps.Control's comment requires.
func BuildCommandDeps(a Adapters, backend string, sandboxes sandbox.SandboxRepository, capacity sandbox.MaxSandboxes, machines *sandbox.Machines, locks *sandbox.Locks) cmdp.Deps {
	return wiring.CommandDeps(a, backend, wiring.SharedState{
		Sandboxes: sandboxes,
		Capacity:  capacity,
		Machines:  machines,
		Locks:     locks,
	})
}

// buildSnapshotDeps is the snapshot slice's wiring: the lifecycle half plus the
// explicit-snapshot store and its registry.
//
// The snapshot store and its registry are per WIRING, not per request: the
// registry is the in-process record of which snapshots exist, and a use case that
// minted its own would not see what the snapshot service stored. The store comes
// from the adapter set (the real artifact store, or the fake's double), so the
// two backends differ in the tree behind it and nowhere else.
func BuildSnapshotDeps(a Adapters, backend string, sandboxes sandbox.SandboxRepository, capacity sandbox.MaxSandboxes, machines *sandbox.Machines, locks *sandbox.Locks) snapshot.Deps {
	return wiring.SnapshotDeps(a, backend, wiring.SharedState{
		Sandboxes: sandboxes,
		Capacity:  capacity,
		Machines:  machines,
		Locks:     locks,
	})
}
