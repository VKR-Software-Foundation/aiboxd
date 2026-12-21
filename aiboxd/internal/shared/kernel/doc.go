// Package kernel is a shared value slice: it holds the value objects every
// other slice in aiboxd needs — the session working directory, the in-guest
// exit status, the backend names, the snapshot-id rules, and the operator's
// policy for the gid of an image whose User names only a uid.
//
// It may depend only on the standard library; the rule is enforced by internal/shared/kernel/tests/imports_test.go.
//
// The package is STDLIB ONLY, and internal/shared/kernel/tests/imports_test.go is what
// enforces it. Everything here is needed by at least two slices that must not
// import each other (the artifact store and the HTTP adapter for the working
// directory, the command slice and the runtime adapters for the exit status, the
// options model and composition/wiring for the backend names, the sandbox
// aggregate and the snapshot slice for the snapshot-id rules), so the values sit
// below them rather than in any one of them.
package kernel
