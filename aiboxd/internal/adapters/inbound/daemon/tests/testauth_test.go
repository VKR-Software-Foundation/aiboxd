package tests

import (
	"net/http"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon"
)

// This file carries the one thing every test in this external package now needs:
// the bearer token the server requires. It lives here rather than in each test
// so a new file in the package starts from the same credential the binary's
// clients use, and so the value is visible in one place.
//
// testToken is NOT a secret and not a JWT: it is the value handed to the server
// under test, and the same one the conformance driver is given
// (conformance/live.mjs).
const testToken = "test-token-not-a-jwt"

// serverOptions is what a test passes to daemon.NewSandboxServer. It exists
// instead of a literal so that a route added with a token requirement cannot
// leave one test in this package constructing an unauthenticated server.
func serverOptions() daemon.ServerOptions {
	return daemon.ServerOptions{AuthToken: testToken}
}

// authorize adds the credential to a request. Every client in this package goes
// through it, which is what keeps an expired header from looking like a
// handler bug in a failure message.
func authorize(t *testing.T, r *http.Request) *http.Request {
	t.Helper()
	r.Header.Set("Authorization", "Bearer "+testToken)
	return r
}

// authed and unauthed are the two request shapes every existing test needs.
// They are explicit rather than defaulted on the harness so that a test which
// forgot one is obvious at the call site.
func authed(r *http.Request) *http.Request {
	r.Header.Set("Authorization", "Bearer "+testToken)
	return r
}
