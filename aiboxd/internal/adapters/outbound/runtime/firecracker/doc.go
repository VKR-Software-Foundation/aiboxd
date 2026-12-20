// Package firecracker is an outbound adapter slice:
// it implements sandbox.Runtime with the jailer and Firecracker invocation.
// It may depend on the domain model and ports, shared image and its own subpackages; the rule is enforced by internal/adapters/outbound/runtime/firecracker/tests/imports_test.go.
package firecracker
