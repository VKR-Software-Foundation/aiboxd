package kernel

import (
	"errors"
	"fmt"
)

// ErrInvalidSnapshotID is a snapshot id that is not a safe path component.
//
// It is separate from a sandbox id's refusal because a snapshot id is minted by
// the process, not chosen by a client: a refusal here is a bug in this process
// rather than a 400 on a request. It sits in the kernel because two slices
// validate against it — the sandbox aggregate's snapshot reference and the
// snapshot slice's own id — and neither may import the other.
var ErrInvalidSnapshotID = errors.New("invalid snapshot id")

// SnapshotIDCharset is the alphabet a snapshot id may use: the same set the
// jailer accepts for a sandbox id, and for the same reason — a snapshot id
// becomes a directory name under the artifact store. It is stated separately
// rather than aliased to the sandbox alphabet because the two are different
// rules that happen to agree today; a future widening of one must be a decision
// about both.
const SnapshotIDCharset = "[A-Za-z0-9.-]"

// ValidateSnapshotID refuses an id that is not a single safe path component.
//
// The check is structural, not cosmetic: "." and ".." are refused BY NAME (a
// charset check alone would accept them, and they resolve to the directory
// above), and the separator characters are absent from the alphabet, so no id
// this accepts can climb out of the directory it names.
func ValidateSnapshotID(id string) error {
	if id == "" {
		return fmt.Errorf("%w: empty", ErrInvalidSnapshotID)
	}
	for j := 0; j < len(id); j++ {
		c := id[j]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '-' || c == '.':
			// '.' is allowed INSIDE an id ("a.b") but not as the whole id: see
			// the "." / ".." check below.
		default:
			return fmt.Errorf("%w: %q contains %q; ids are %s", ErrInvalidSnapshotID, id, string(c), SnapshotIDCharset)
		}
	}
	if id == "." || id == ".." {
		return fmt.Errorf("%w: %q is a directory reference", ErrInvalidSnapshotID, id)
	}
	return nil
}
