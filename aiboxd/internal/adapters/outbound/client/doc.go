// Package client is an outbound adapter slice:
// it is the HTTP client for a running daemon, duplicating the wire types on purpose.
// It may depend only on the standard library and its own subpackages; the rule is
// enforced by internal/adapters/outbound/client/tests/imports_test.go.
//
// It is the HTTP client for a RUNNING aiboxd: the commands a human or a script
// types in order to drive the daemon's sandboxes.
//
// # Why the wire types are duplicated here
//
// This package deliberately does NOT import internal/adapters/inbound/daemon (the server). Its
// DTOs are a second, independent copy of the shapes the daemon renders, and that
// duplication is the point: a client that borrowed the server's types would
// compile happily through a wire change, because the server and the client would
// have changed together. The duplication is what turns "the daemon started
// emitting a different body" into two packages disagreeing instead of one package
// agreeing with itself. This package's tests therefore carry hand-written bodies,
// not the adapter's.
//
// The same reasoning rules out the error codes: the daemon's code strings are
// DATA on the wire, so they are read from the response, not referenced from the
// server package.
//
// # The standard library and its own subpackages only
//
// It imports nothing but the standard library and its own subpackages, and
// internal/adapters/outbound/client/tests pins that from both ends: a source scan
// over every non-test directory, and `go list -deps` over the whole graph. A
// dependency on any other aiboxd package — even the daemon itself — would
// re-couple the two readings of the wire.
//
// # What it is not
//
// It is not a second configuration chain. The address and the token come from
// the caller — the CLI resolves them through the SAME options chain `run` uses
// (flag, AIBOXD_*, config file, token file) — because a client with its own chain
// would be able to disagree with the daemon about which port and which credential
// are in force. New takes both as plain values for that reason.
//
// # How the package is split
//
// This root is a thin facade: client.go holds the Client and its constructor,
// verbs.go forwards every verb, and surface.go re-exports the public types and
// constants as aliases so callers keep importing only this path. The
// implementation lives in cohesive subpackages with a one-way dependency DAG:
// wire <- transport <- {sandbox, snapshot, command, files} <- root.
package client
