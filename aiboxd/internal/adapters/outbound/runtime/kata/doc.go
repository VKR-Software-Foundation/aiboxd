// Package kata is an outbound adapter slice:
// it implements the guest-agent and command ports over the kata-agent vsock protocol.
// It may depend on domain slices, shared values, its transport dependencies and its own subpackages; the rule is enforced by internal/adapters/outbound/runtime/kata/tests/imports_test.go.
//
// This package is the facade over the kata-agent adapter. The implementation
// lives one directory down, split by responsibility:
//
//   - guest/ implements the agent port — provisioning, exec, the exec stream,
//     the stdin verbs, readiness and the filesystem sync.
//   - payload/ builds the kata-agent request messages, as a pure function of
//     domain values (no transport, no ttrpc, no I/O).
//   - transport/ is the Firecracker vsock muxer client.
//   - protocols/ and protocols/grpc/ are the generated agent protocol.
//
// This package exists so the split costs callers nothing: a consumer names
// kata.Agent and kata.NewAgent exactly as it did before, and the compiler keeps
// the boundary honest — the facade imports guest and nothing else, and guest
// cannot import the facade.
package kata
