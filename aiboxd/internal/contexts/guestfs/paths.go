package guestfs

import (
	"fmt"
	"path"
	"strings"
)

// Path rules. Two different bases, deliberately two different checks:
//
//   - write resolves a TAR ENTRY NAME against the caller's x-cwd. The entry must
//     stay RELATIVE to that base, and the base is whatever the client sent.
//   - read and mkdir resolve one {path, cwd} pair against the sandbox ROOT, which
//     is the container's "/". The path may be absolute there, and the climb is
//     judged against "/" rather than against a prefix.
//
// ResolveUnderBase is not reused for the second: its input is a name that must
// stay under a caller-chosen base, while read/mkdir already have one path and the
// fixed container root as the base. Copying it would apply a base that does not
// exist on those routes.

// ResolveUnderBase joins name onto base and refuses the result if it leaves base.
//
// Both the cleaned join AND the raw entry are checked. The join alone is not
// enough: Go's path.Join collapses "a/../../b" to "../b", so a single check on the
// join would catch that, but an entry that starts with "/" replaces the base
// entirely and a join check alone would then only prove the result is absolute.
func ResolveUnderBase(base, name string) (string, error) {
	if path.IsAbs(name) {
		// A leading slash would make path.Join discard base.
		return "", &PathEscapesBaseError{Entry: name}
	}
	// Clean the base and make it end in "/" so the prefix test is a plain string
	// comparison. The trailing slash is what makes base "/" work: its cleaned
	// form is "/", already slash-terminated, while for any other base the
	// separator has to be added or "…/projection" would match "…/project".
	cleanBase := path.Clean(base)
	prefix := cleanBase
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	joined := path.Join(cleanBase, name)
	if !strings.HasPrefix(joined, prefix) {
		return "", &PathEscapesBaseError{Entry: name}
	}
	return joined, nil
}

// ResolveGuestPath resolves {path, cwd} to one absolute guest path, refusing one
// that leaves the sandbox.
//
// # Resolution
//
// It follows normalizePath.js:19 exactly: an absolute path is normalized and
// used; a relative path is joined onto cwd. cwd must be absolute, because the SDK
// itself refuses to send anything else (normalizePath.js:17 throws "cwd dir must
// be absolute" before a request exists), so an absolute cwd is the only value that
// can arrive from this client.
//
// An ABSENT cwd is refused for a RELATIVE path only. The SDK's filesystem API
// passes just a path (filesystem.js:132 `{ path }`), so readFile and mkdir send
// cwd-less bodies; when that path is absolute normalizePath never consults cwd
// (normalizePath.js:19), so refusing it would reject the SDK's own documented
// call (conformance/driver.mjs:85). A RELATIVE path with no cwd has no meaning the
// SDK defines, and this backend will not invent one: write takes the same stance
// for a missing x-cwd.
//
// # Containment
//
// The sandbox's root IS the container root "/" (the guest agent's namespace is
// mounted there — the same fact that makes CopyFile to
// /run/kata-containers/rootfs+<path> address every container path). The rule is
// therefore, in this order:
//
//  1. The RAW join must not climb above "/". This is checked before Clean,
//     because Clean folds "/../../etc" to "/etc" — an ordinary absolute path
//     whose cleaned form proves nothing about the climb.
//  2. The cleaned path must still be absolute.
//  3. The cleaned path must not climb either (a no-op after 1, kept as a
//     belt-and-braces check on the value actually handed to the guest).
//
// Once resolved, the path is the guest path itself; no further join happens, and
// every command passes it as a separate argv element, so it cannot be
// re-interpreted by a shell.
func ResolveGuestPath(p, cwd string) (string, error) {
	var raw, cleaned string
	switch {
	case path.IsAbs(p):
		// normalizePath.js:19: an absolute path is normalized and used, and cwd
		// is never read.
		raw = p
		cleaned = path.Clean(p)
	case cwd == "":
		return "", ErrCwdRequired
	case !path.IsAbs(cwd):
		return "", fmt.Errorf("%w: cwd must be an absolute path, got %q", ErrBadPath, cwd)
	default:
		// path.Join cleans as it joins (normalizePath.js:19 uses posix.join for
		// the relative case), so raw is the join WITHOUT a second clean step:
		// the climb is judged on what the caller asked for, not on what Clean
		// made of it.
		cleaned = path.Join(cwd, p)
		raw = strings.TrimSuffix(cwd, "/") + "/" + p
	}

	// The climb test runs on the RAW join, before Clean can fold it: Clean turns
	// "/../../etc" and "/vercel/../../etc" into "/etc", which is a perfectly
	// ordinary absolute path — so checking the cleaned form alone would accept a
	// path that climbed above "/" and hand the guest a command the caller never
	// legitimately named.
	if EscapesRoot(raw) {
		return "", &PathEscapesBaseError{Entry: p}
	}
	if !path.IsAbs(cleaned) {
		return "", &PathEscapesBaseError{Entry: p}
	}
	if EscapesRoot(cleaned) {
		return "", &PathEscapesBaseError{Entry: p}
	}
	return cleaned, nil
}

// EscapesRoot reports whether a "/"-separated path walks above the root.
//
// It tracks depth rather than trusting Clean: every ".." segment decrements,
// every other non-empty non-"." segment increments, and a ".." seen at depth 0 is
// a climb out of "/". That is the one property the sandbox root has — it is the
// top of the tree the guest sees — so it is checked directly instead of being
// inferred from a prefix comparison against a base that is "/".
func EscapesRoot(p string) bool {
	depth := 0
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			if depth == 0 {
				return true
			}
			depth--
		default:
			depth++
		}
	}
	return false
}
