// Package daemon is an inbound adapter slice:
// it owns the HTTP adapter: server, route table, handlers, DTOs and wire views.
// It may depend on the domain slices and its own subpackages; the rule is enforced by internal/adapters/inbound/daemon/tests/imports_test.go.
//
// It is the HTTP adapter's ROOT. It owns the Server, the route table and the
// composition seam; the generic dispatcher, path matching, auth gate, body cap
// and route-scoped read deadlines live in the router subpackage; everything a
// route DOES lives in the handlers subpackage and its feature packages, the
// error envelope and the gate in httpx, the wire bodies in dto, and the
// per-sandbox wire state in views.
//
// # Why the root is this thin
//
// It is deliberately the thinnest layer in the tree: it does not construct a
// sandbox, run a command or reach for a Kata detail — those are the use cases and
// the adapters that back them. TestDaemonImportsOnlyItsAllowedSlices enforces the
// direction of the dependency per directory, and no subpackage may import this
// one: the adapters depend inwards, never back.
//
// # Compatibility names
//
// The DTO aliases below are the names the black-box suite in ./tests and the
// CLI still spell. They are aliases and forwarders onto the subpackages, not
// second implementations: there is exactly one DTO family. The HTTP envelope
// (httpx) is deliberately NOT re-exported here: it stays at the dispatcher and
// handler edge.
package daemon
