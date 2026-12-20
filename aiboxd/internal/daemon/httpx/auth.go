package httpx

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

// The bearer-token gate.
//
// # Why a shared token, and why it is REQUIRED
//
// The daemon runs as root and its API creates VMs, execs in them and reads and
// writes their filesystems. A shared token is the smallest credential that
// closes that door without inventing a user model, TLS, or per-sandbox
// authority — none of which is in scope.
//
// There is no insecure default and no "auth disabled" switch. The composition
// root refuses to start without a token (cmd/aiboxd/backend.go), and Authorize
// refuses every request when the configured token is empty. Those are the same
// rule at two layers: a deployment cannot end up unauthenticated by forgetting,
// only by not running.
//
// # The wire form is the SDK's, unchanged
//
// The pinned SDK already sends `Authorization: Bearer <token>` on every request
// (api-client.js builds the header from its `token` option), so enforcing the
// header needs NO wire change: the SDK is already right about it.
//
// # Sources that are deliberately refused
//
// The token is accepted in the Authorization header and nowhere else. A query
// parameter, a cookie and an X-Auth header are each a second surface to keep
// secured, with its own logging and caching pitfalls; one surface is the whole
// scope.

// bearerScheme is the RFC 7235 auth scheme. The comparison against the request
// is case-insensitive (RFC 7235 §2.1), so it is normalised rather than compared
// literally.
const bearerScheme = "Bearer"

// ErrUnauthenticated is the ONE 401 this API emits.
//
// A single error value rather than an Errorf at each site is deliberate: the
// missing-credential, wrong-scheme and wrong-token paths must be
// indistinguishable to the caller, and the simplest way to guarantee that is
// for them to be the same value. It carries no part of the presented header and
// nothing about the configured token.
var ErrUnauthenticated = Errorf(CodeUnauthorized, "missing or invalid Authorization: Bearer credential")

// Authorize is the gate. It returns nil when the request presents the configured
// token in the standard form, and *APIError otherwise.
//
// The dispatcher calls it BEFORE it looks at the path, before any handler
// decodes a body and before any use case is reached. That ordering is what makes
// an unauthenticated create leave no sandbox, no artifact and no jail.
//
// An empty configured token is a wiring bug, and the safe reading of a wiring
// bug is "nothing authenticates". It is checked FIRST so the empty case cannot
// be satisfied by an empty presented token.
func Authorize(configured string, r *http.Request) error {
	if configured == "" {
		return ErrUnauthenticated
	}
	presented, ok := headerToken(r)
	if !ok {
		return ErrUnauthenticated
	}
	return verifyBearer(configured, presented)
}

// headerToken extracts the credential from `Authorization: Bearer <token>`.
//
// The returned bool is false for every form that is not exactly that: no
// header, another scheme (Basic, Digest, Token), a scheme with no credential,
// or a value with embedded or trailing whitespace. The credential itself is
// returned unmodified — trimming it would silently accept `Bearer  tok` and
// `Bearer tok `, which are different strings on the wire.
func headerToken(r *http.Request) (string, bool) {
	// Header.Get returns the FIRST value, which is what a client sent. A
	// second Authorization header is not merged into the credential: it is
	// ignored, so it cannot be used to smuggle a token past a proxy that only
	// inspects the first.
	raw := r.Header.Get("Authorization")
	scheme, credential, found := strings.Cut(raw, " ")
	if !found {
		return "", false
	}
	// RFC 7235: the scheme is case-insensitive. Everything else is exact.
	if !strings.EqualFold(scheme, bearerScheme) {
		return "", false
	}
	if credential == "" || strings.ContainsAny(credential, " \t") {
		return "", false
	}
	return credential, true
}

// verifyBearer compares the presented credential to the configured token in
// constant time, and answers the SAME 401 for a wrong token as for a missing
// one.
//
// # Why constant time, and why the length check is allowed
//
// A byte-wise `==` returns as soon as two strings differ, so how long it takes
// leaks how long a prefix matched; given enough requests that is enough to
// recover a token one byte at a time. subtle.ConstantTimeCompare examines every
// byte it is handed. Its own documentation sanctions comparing the lengths
// first, because a length is not secret in the way a prefix match is.
//
// # Why the two failures share one message
//
// "missing" and "wrong" tell an unauthenticated caller whether a token is even
// required, and whether the one they have is close. The 401 therefore says the
// same thing either way and never echoes any part of the presented value.
func verifyBearer(configured, presented string) error {
	// Subtle.ConstantTimeCompare is always CALLED, on equal-length inputs, so
	// the two paths do the same work. The length check in front of it is the
	// one crypto/subtle's own documentation sanctions: a length is not the
	// secret a prefix match is.
	if len(presented) != len(configured) {
		return ErrUnauthenticated
	}
	if subtle.ConstantTimeCompare([]byte(configured), []byte(presented)) != 1 {
		return ErrUnauthenticated
	}
	return nil
}
