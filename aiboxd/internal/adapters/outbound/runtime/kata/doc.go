// Package kata is an outbound adapter slice:
// it implements the guest-agent and command ports over the kata-agent vsock protocol.
// It may depend on domain slices, shared values, its transport dependencies and its own subpackages; the rule is enforced by internal/adapters/outbound/runtime/kata/tests/imports_test.go.
package kata
