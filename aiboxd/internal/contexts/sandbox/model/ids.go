package model

import (
	"fmt"
	"strings"
)

// SandboxIDCharset is the alphabet a sandbox id may use, and it is NOT ours to
// widen: it is what the firecracker jailer accepts.
//
// The jailer's own rule is the tighter one — [A-Za-z0-9.-], with no '_' — and it
// re-checks the id AFTER create has returned, so an id it refuses would have
// been accepted by the API, built (network, artifacts, a boot attempt) and then
// failed with a 500 once the jailer exited. That is exactly what a live run did
// with the name "alpine_3.20":
//
//	boot "alpine_3.20": firecracker: jailer exited with code 1 before writing
//	its pid file; ... Invalid instance ID: Invalid char (_) at position 6
//
// So the domain keeps the intersection: every accepted id is bootable. If a
// future jailer accepts more, widen THIS constant and the adapter picks it up
// through sandbox.ValidateSandboxID — do not add a second copy in the adapter,
// which is how the original two rules drifted apart.
//
// Note this governs SANDBOX IDS only. Host names derived from an id, such as the
// TAP/netns names the network adapter builds, are a different alphabet and may
// contain anything their kernel interface accepts (network fitName uses '_').
//
// The constant is for READERS of this package. The validation MESSAGE must not
// quote it as an internal name: it is a wire-visible string, so it states the
// alphabet itself and leaves the jailer rationale here.
const SandboxIDCharset = "[A-Za-z0-9.-]"

// MaxSandboxIDLen bounds a sandbox id in bytes.
//
// An id is copied into a directory name, a jail directory, a netns name, a TAP
// name and the jailer's --id. The tightest fixed limit on that path is
// IFNAMSIZ: a TAP name is 15 bytes including its prefix, so a longer id forces
// the network adapter's fitName to cut the human-readable part before it ends.
// 32 is also the length of the jail session id the operator already uses.
const MaxSandboxIDLen = 32

// validateID enforces SandboxIDCharset and MaxSandboxIDLen, and refuses the two
// names that are path components rather than names. The adapter validates
// through ValidateSandboxID, so this table is the only one there is.
//
// The message names the rule, not the reason: a client can act on "ids are
// [A-Za-z0-9.-]" and can do nothing with the jailer's diagnostics. The reason
// lives on SandboxIDCharset, where the next reader of this code needs it.
func validateID(id string) error {
	if id == "" || strings.TrimSpace(id) != id {
		return fmt.Errorf("%w: %q is empty or padded", ErrInvalidID, id)
	}
	if id == "." || id == ".." {
		// Legal characters, but every path built from one of them resolves
		// somewhere else: "." is the directory itself and ".." is its parent.
		return fmt.Errorf("%w: %q is a path component, not a name; ids are %s",
			ErrInvalidID, id, SandboxIDCharset)
	}
	if len(id) > MaxSandboxIDLen {
		return fmt.Errorf("%w: %q is %d characters; ids are at most %d characters of %s",
			ErrInvalidID, id, len(id), MaxSandboxIDLen, SandboxIDCharset)
	}
	for j := 0; j < len(id); j++ {
		c := id[j]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-' || c == '.':
		// '_' is deliberately absent: it is rejected here because the VMM's
		// jailer refuses it (see SandboxIDCharset). Adding it back reintroduces
		// a 500 at boot for a name create accepted.
		default:
			return fmt.Errorf("%w: %q contains %q; ids are %s", ErrInvalidID, id, string(c), SandboxIDCharset)
		}
	}
	return nil
}

// ValidateSandboxID is validateID for a caller outside the domain — the
// firecracker adapter, which must refuse an un-bootable id before it stages a
// jail. It exists so that adapter does not carry its own copy of the alphabet:
// a second copy is what let "alpine_3.20" past create and fail at boot.
func ValidateSandboxID(id string) error { return validateID(id) }
