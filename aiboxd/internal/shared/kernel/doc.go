// Package kernel is a shared value slice:
// it holds the value objects every other slice needs.
// It may depend only on the standard library; the rule is enforced by internal/shared/kernel/tests/imports_test.go.
// Package kernel holds the value objects every other slice in aiboxd needs:
// the session working directory, the in-guest exit status, and the operator's
// policy for the gid of an image whose User names only a uid.
//
// The package is STDLIB ONLY, and internal/shared/kernel/tests/imports_test.go is what
// enforces it. Everything here is needed by at least two slices that must not
// import each other (the artifact store and the HTTP adapter for the working
// directory, the app use cases and the runtime adapters for the exit status), so
// the values sit below them rather than in any one of them.
package kernel
