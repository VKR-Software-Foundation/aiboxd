package tests

import (
	"testing"

	"aiboxd/internal/adapters/outbound/host/install"
)

// TestJailerNoFileDerivation is the whole rule: configured if non-zero, else
// min(hostHard, ceiling).
//
// The table carries the two cases that make each half of the expression necessary:
// a host hard limit BELOW the ceiling (the host wins) and one ABOVE it (the ceiling
// wins). A derivation that ignored either term passes one row and fails the other.
//
// MUTATION: ignore ceiling (return min(hostHard, configured)) -> red on the row where
// ceiling binds.
// MUTATION: ignore hostHard (return ceiling) -> red on the row where the host binds.
func TestJailerNoFileDerivation(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		configured, ceiling, hard uint64
		want                      uint64
	}{
		{name: "configured wins over everything", configured: 4096, ceiling: 1048576, hard: 100, want: 4096},
		{name: "derived, ceiling binds", configured: 0, ceiling: 1024, hard: 1048576, want: 1024},
		{name: "derived, host binds", configured: 0, ceiling: 1048576, hard: 4096, want: 4096},
		{name: "derived, equal", configured: 0, ceiling: 8192, hard: 8192, want: 8192},
		{name: "derived, default ceiling on a huge host", configured: 0, ceiling: 1048576, hard: 4294967296, want: 1048576},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := install.NoFile(tc.configured, tc.ceiling, tc.hard); got != tc.want {
				t.Errorf("jailerNoFile(%d, %d, %d) = %d, want %d",
					tc.configured, tc.ceiling, tc.hard, got, tc.want)
			}
		})
	}
}
