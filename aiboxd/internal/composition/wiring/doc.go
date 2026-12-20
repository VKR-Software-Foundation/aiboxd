// Package wiring is a composition slice:
// it is the one composition root that maps ports to concrete adapters.
// It may depend on domain slices, adapter facades and shared values; the rule is enforced by internal/composition/wiring/tests/imports_test.go.
package wiring
