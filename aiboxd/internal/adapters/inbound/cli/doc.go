// Package cli is an inbound adapter slice:
// it owns the command surface: dispatch, flags, verbs and the backend wiring.
// It may depend on the domain slices, outbound adapter facades and shared values; the rule is enforced by internal/adapters/inbound/cli/tests/imports_test.go.
package cli
