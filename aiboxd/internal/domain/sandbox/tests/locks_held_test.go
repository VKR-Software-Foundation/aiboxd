package tests

import (
	"context"
	"testing"

	"aiboxd/internal/domain/sandbox"
)

// TestLocksHeldCountTracksLiveEntries pins the diagnostic the leak checks in
// OTHER packages read (the cancelled-create test in compensation_context_test.go
// asserts the table is empty afterwards).
//
// The count is the number of ids with a live or waiting holder. Its contract has
// exactly two edges and both are asserted here, because a count that only ever
// went UP would satisfy "an entry exists while held" while hiding the leak the
// callers are looking for:
//
//   - 0 for a fresh table,
//   - 1 while an id is held,
//   - back to 0 once the last holder releases.
func TestLocksHeldCountTracksLiveEntries(t *testing.T) {
	locks := sandbox.NewLocks()
	if n := locks.Held(); n != 0 {
		t.Fatalf("Held() on a fresh table = %d, want 0", n)
	}

	release, err := locks.Acquire(context.Background(), "sb-1")
	if err != nil {
		t.Fatal(err)
	}
	if n := locks.Held(); n != 1 {
		t.Fatalf("Held() while sb-1 is held = %d, want 1", n)
	}

	release()
	if n := locks.Held(); n != 0 {
		t.Fatalf("Held() after every release = %d, want 0: the entry leaked", n)
	}
}
