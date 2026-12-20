package tests

import (
	"errors"
	"testing"

	"aiboxd/internal/shared/kernel"
)

// A snapshot id becomes a directory name under the artifact store, so the check
// is structural rather than cosmetic: the charset excludes every path separator
// and the walking names are refused by name. It lives in the kernel because two
// slices validate against it (the aggregate's snapshot reference and the
// snapshot slice's own id), and a second copy is how two rules drift apart.
func TestValidateSnapshotID(t *testing.T) {
	for _, id := range []string{"snap-1", "snap-2", "a.b", "A-Z.0-9", "x"} {
		if err := kernel.ValidateSnapshotID(id); err != nil {
			t.Errorf("ValidateSnapshotID(%q) = %v, want nil", id, err)
		}
	}
	for _, id := range []string{
		"", "../x", ".", "..", "a/b", "a\\b", "a_b", "snap 1", "/snap", "snap\n",
	} {
		if err := kernel.ValidateSnapshotID(id); !errors.Is(err, kernel.ErrInvalidSnapshotID) {
			t.Errorf("ValidateSnapshotID(%q) = %v, want ErrInvalidSnapshotID", id, err)
		}
	}
}

// TestValidateSnapshotIDRefusesTraversalByTheWholeID pins the two names that are
// legal characters but resolve somewhere else. A charset check alone accepts
// them, so the refusal is a separate rule and deserves its own assertion.
func TestValidateSnapshotIDRefusesTraversalByTheWholeID(t *testing.T) {
	for _, id := range []string{".", ".."} {
		err := kernel.ValidateSnapshotID(id)
		if !errors.Is(err, kernel.ErrInvalidSnapshotID) {
			t.Fatalf("ValidateSnapshotID(%q) = %v, want ErrInvalidSnapshotID", id, err)
		}
	}
}
