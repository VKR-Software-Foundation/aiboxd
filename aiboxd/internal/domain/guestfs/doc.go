// Package guestfs is a domain slice:
// it owns the filesystem rules the fs/* routes serve.
// It may depend only on the standard library; the rule is enforced by internal/domain/guestfs/tests/imports_test.go.
// Package guestfs owns the filesystem rules the fs/* routes serve: the gzip'd tar
// decode and its size bounds, the path-escape refusals, the exec commands that
// install a file inside a container, and the read/mkdir orchestration.
//
// # Why the rules are not in the HTTP adapter
//
// Every one of them is a decision about the GUEST, not about the request: a
// traversal is refused because the container's root is the top of the tree, a
// chunk is sized because MAX_ARG_STRLEN is what binds execve, and a file is
// installed by one rename because a partially written target is not a file. An
// adapter that owned them would put the containment rule in the same package as
// the JSON decoder, and the next route that writes a file would have to copy it.
//
// # The wire shape is still the adapter's
//
// This package takes an io.Reader for the archive and returns what the guest must
// run. It does NOT decode a request body, choose a status, or render a response.
// The x-cwd header and the {path, cwd} body are the adapter's; the refusal of an
// entry that escapes the base is this package's.
//
// # Who issues the execs
//
// These files build commands, they do not run them. The execs are issued through
// the agent the caller hands in (an exec-in-guest func), so this package does NOT
// import internal/domain/command: the commands it builds are plain value structs that
// the caller's adapter turns into ports. The one thing it names from the live
// guest is the RESULT shape, which it takes as a narrow local type.
package guestfs
