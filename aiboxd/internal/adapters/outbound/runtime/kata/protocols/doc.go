// Package protocols is an outbound adapter slice:
// it holds the generated kata-agent protocol bindings.
// It is exempt from the hand-written dependency rules; the rule is enforced by internal/adapters/outbound/runtime/kata/tests/imports_test.go.
// Package protocols holds the Protocol Buffer bindings that describe the
// kata-agent wire protocol. Every message type here is generated; none of it
// is written by hand.
//
// Provenance: the files were generated from kata-containers 4.4.0 and copied
// verbatim from this repository's probe at
// demo/agent-probe/internal/kata/protocols/. The demo is the reference
// implementation that has actually talked to a kata-agent, so reusing its
// bindings is what keeps the two halves of this repository on one wire
// definition instead of two drifting guesses.
//
// The only edit on copy is the internal import path: the generated ttrpc
// service stubs imported kata-agent-probe/internal/kata/protocols, which
// cannot resolve inside module aiboxd, so those two import lines name
// aiboxd/internal/adapters/outbound/runtime/kata/protocols instead. Nothing else differs, and
// the files should be replaced wholesale — not patched — if they are ever
// regenerated.
//
// The grpc subpackage (aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc) holds
// agent.proto's messages and the ttrpc client/server stubs; this package holds
// the shared types.proto messages that agent.proto embeds.
package protocols
