// Package client is an outbound adapter slice:
// it is the HTTP client for a running daemon, duplicating the wire types on purpose.
// It may depend only on the standard library; the rule is enforced by internal/adapters/outbound/client/tests/imports_test.go.
package client
