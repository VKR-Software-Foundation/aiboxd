package tests

import (
	"testing"

	"aiboxd/internal/shared/kernel"
)

// TestExitCodeSucceeded pins the only behaviour ExitCode has: a zero status
// means success and any other status does not.
//
// The zero value is load-bearing — a caller that never sets a code gets
// ExitCode(0), which is a successful exit — so this asserts it directly rather
// than leaving it to the use cases that happen to build an ExecResult.
func TestExitCodeSucceeded(t *testing.T) {
	for _, tc := range []struct {
		code int
		want bool
	}{
		{code: 0, want: true},
		{code: 1, want: false},
		{code: 7, want: false},
		{code: 255, want: false},
	} {
		if got := kernel.ExitCode(tc.code).Succeeded(); got != tc.want {
			t.Errorf("ExitCode(%d).Succeeded() = %v, want %v", tc.code, got, tc.want)
		}
	}

	var zero kernel.ExitCode
	if !zero.Succeeded() {
		t.Fatal("the zero ExitCode must report success; it is what a caller that never sets a code gets")
	}
}
