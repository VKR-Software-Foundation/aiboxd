package httpapi_test

import (
	"net/http"
	"testing"

	"aiboxd/internal/adapters/httpapi"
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

// serverOptions is what a test passes to httpapi.NewSandboxServer. It exists
// instead of a literal so that a route added with a token requirement cannot
// leave one test in this package constructing an unauthenticated server.
func serverOptions() httpapi.ServerOptions {
	return httpapi.ServerOptions{AuthToken: testToken}
}

// authorize adds the credential to a request. Every client in this package goes
// through it, which is what keeps an expired header from looking like a
// handler bug in a failure message.
func authorize(t *testing.T, r *http.Request) *http.Request {
	t.Helper()
	r.Header.Set("Authorization", "Bearer "+testToken)
	return r
}
