// Package fake is the in-memory backend (also used as a test double): it holds
// in-memory implementations of the ports the domain slices define.
// It may depend on domain slices and the standard library; the rule enforced by
// internal/adapters/outbound/fake/tests/imports_test.go.
//
// The package provides in-memory implementations of every port, with call
// recording, so use cases can be exercised without root, without Firecracker
// and without network.
//
// This package is the production in-memory backend selected by -backend=fake
// and also a test double; that is deliberate, so the CLI runs anywhere. It is
// NOT a stand-in for a real adapter — it models no kernel behaviour and makes
// no claims about one.
package fake
