// Package kata is the facade over the kata-agent adapter.
//
// The implementation lives one directory down, split by responsibility:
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

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/guest"
)

// Agent is the kata-agent implementation of the command and sandbox agent
// ports. Every verb dials the machine's vsock socket per call; nothing here
// caches a connection, which is why it is safe for a VM that goes away.
//
// It is an alias, not a wrapper: *kata.Agent and *guest.Agent are the SAME
// type, so a caller may pass a *kata.Agent where guest's own tests built one,
// and every method (including the exported WaitBudget field) is visible here
// without re-declaration.
type Agent = guest.Agent

// NewAgent returns an adapter that talks to kata-agent on guestPort. A zero
// port means the agent's default, 1024.
func NewAgent(guestPort uint32) *Agent { return guest.NewAgent(guestPort) }

// ErrStreamReadFailed reports that a read of the guest's output failed, so the
// stream is TRUNCATED: what the consumer saw is not everything the command
// wrote. Re-exported because a consumer that classifies a failed exec needs to
// recognise the sentinel, and it is not part of command.ExecStream.
var ErrStreamReadFailed = guest.ErrStreamReadFailed
