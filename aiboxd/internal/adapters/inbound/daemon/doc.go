// Package daemon is an inbound adapter slice:
// it owns the HTTP adapter: server, route table, handlers, DTOs and wire views.
// It may depend on the domain slices and its own subpackages; the rule is enforced by internal/adapters/inbound/daemon/tests/imports_test.go.
package daemon
