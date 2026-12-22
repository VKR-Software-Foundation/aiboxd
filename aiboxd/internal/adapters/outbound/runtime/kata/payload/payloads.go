// Package payload builds the kata-agent request payloads.
//
// Everything here is a pure function of domain values: no transport, no
// ttrpc, no I/O. The package exists because four fields of the agent protocol
// were each wrong at least once, and every one of them failed silently or
// opaquely in the guest. Keeping the construction in one tested place is what
// makes those corrections survive the next edit.
//
// It is its own package rather than a corner of the adapter, so the rule is
// enforced by the compiler: a builder here cannot dial, and it cannot reach
// the guest/ implementation, because neither is on its import list.
//
// The demo (demo/agent-probe) is the reference: it is the half of this
// repository that has actually talked to kata-agent 4.4.0, so where a value
// looks arbitrary it is taken from there rather than re-derived.
//
// The payload builders are grouped by the part of the agent protocol they
// describe: payload_spec.go (the OCI spec and its env), payload_container.go
// (storages and the pause/real containers), payload_interface.go (the guest
// NIC), payload_routes.go (the default route), payload_sandbox.go
// (CreateSandbox and its resolvers), payload_capabilities.go (the capability
// policy and the five OCI capability sets), payload_process.go (the process
// half of an exec) and payload_guest_paths.go (the guest shared directory
// CopyFile is rooted at).
package payload
