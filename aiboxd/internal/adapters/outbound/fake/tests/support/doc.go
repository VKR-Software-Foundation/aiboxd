// Package support holds the test-only wrappers the lifecycle use-case suites park
// a fake inside: a boot, a network call and a snapshot-store call, held open so an
// ordering rule can be asserted instead of raced for.
//
// These wrappers are NOT part of internal/adapters/outbound/fake's production surface. They were
// declared in the fake adapter's production files (neighbouring the constructors
// they wrap), which meant an operator reading the daemon's dependencies saw three
// types no production path can construct. They are test doubles and live with the
// tests that use them.
package support
