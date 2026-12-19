package httpapi

import "strings"

// This package is the HTTP adapter. It is deliberately the thinnest layer in
// the tree: it owns the route table, the error envelope and the wire DTOs, and
// nothing else. It does not construct a sandbox, run a command or reach for a
// Kata detail — those are the app use cases and the adapters that back them.
//
// TestHTTPAPIImportsNoAdapter enforces the direction of that dependency: this
// package may import the standard library and aiboxd/internal/{app,domain,
// ports}, and may not import another adapter (kata, fake, ...). Reaching into
// adapters/kata from here would make the HTTP layer depend on how a VM is
// driven, which is precisely what the app layer exists to prevent.

// approvedImports is the closed set of non-stdlib packages this package may
// import. Adding one is a decision, in the same spirit as
// internal/ports/deps_test.go:12-19.
//
// aiboxd/internal/adapters/fake is on the list for TESTS ONLY: the package's
// own server tests wire a real app.CreateSandbox against the in-memory fakes,
// because an HTTP assertion that stubs the use case proves nothing about what
// a client actually receives. TestHTTPAPIImportsNoAdapter still walks the
// non-test files, so a production import of an adapter remains a failure.
var approvedImports = map[string]bool{
	"aiboxd/internal/app":           true,
	"aiboxd/internal/domain":        true,
	"aiboxd/internal/ports":         true,
	"aiboxd/internal/adapters/fake": true,
}

// modulePath is this module's path, from go.mod.
const modulePath = "aiboxd"

// okImport reports whether an import path is permitted. Our own module's paths
// ("aiboxd/...") and third-party modules must both be on the approved list;
// only the standard library is allowed freely, and it is recognised by having
// no dot in its first path element ("net/http", but not "example.com/x").
//
// Checking for a dot before the first slash is not enough to tell them apart:
// "aiboxd/internal/adapters/kata" reaches '/' without ever seeing a dot, so
// that shortcut would wave an adapter import through as stdlib.
func okImport(path string) bool {
	if approvedImports[path] {
		return true
	}
	if strings.HasPrefix(path, modulePath+"/") {
		return false
	}
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}
