// Package sandbox is a domain slice: it is the bounded context that owns a
// sandbox's lifecycle — the aggregate and its state table, the network
// attachment, the resource and capacity value objects, the session identity, and
// the driven ports the create, stop, resume, provision, teardown and settle use
// cases reach the host through.
//
// It may depend on the standard library, shared/kernel, shared/image and its own layers; the rule is enforced by internal/domain/sandbox/tests/imports_test.go.
//
// # What is here and what is not
//
// This package is a FACADE. It declares no logic of its own: it re-exports the
// names of its four layers and forwards their constructors, so every caller
// outside the slice — the command slice, the snapshot service, the HTTP adapter,
// the composition root — keeps importing aiboxd/internal/domain/sandbox and nothing
// deeper.
//
// The layers, and their one-directional dependency:
//
//	model   sandbox.go, sandbox_transition.go, state.go, attachment.go, ids.go,
//	        session.go, resources.go, capacity.go, errors.go — the aggregate,
//	        the transition table, the attachment and the value objects. It is
//	        stdlib-only apart from the kernel and image value objects.
//	ports   runtime.go, guest.go, artifact.go, network.go, ids.go, sandbox.go,
//	        deps.go, ports.go — Runtime, Machine, Diagnoser, Network, ArtifactStore,
//	        GuestAgent, IDGenerator, SandboxRepository, SnapshotSource, the
//	        machine registry and lock-table ports, and Deps, the wired bundle a
//	        use case is constructed against.
//	store   repo.go, machines.go, locks.go — the in-process catalogue, the
//	        machine registry and the per-id lock table that implement them.
//	usecase assess.go, create.go, create_command.go, create_compensate.go,
//	        create_from_snapshot.go, provision.go, resume.go, resume_boot.go,
//	        stop.go, stop_phases.go, stop_teardown.go, errors.go — the lifecycle
//	        verbs.
//
// The package deliberately does NOT own a command's execution, an explicit
// snapshot, or the guest's filesystem: those are the command, snapshot and
// guestfs slices. What it does own is the guest's LIFECYCLE verbs — wait-ready,
// provision, resume, flush — which is exactly what a sandbox's own state
// transitions drive (see GuestAgent).
//
// # The import rule
//
// Every layer may import the standard library, internal/shared/kernel and internal/shared/image,
// and NOTHING else from this module except the layers BELOW it (model → ports →
// store → usecase). This root package imports only its own layers. The rule is
// enforced, layer by layer, by internal/domain/sandbox/tests/imports_test.go rather than
// by this comment.
package sandbox
