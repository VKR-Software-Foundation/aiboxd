package app

import (
	"errors"
	"strings"
	"testing"
)

// TestDepsRequiresStreamer pins the validation of the streaming exec port.
//
// Deps.validate exists so a half-wired Deps fails at composition-root time, with
// a message naming the missing field, rather than panicking later on the first
// streamed command. Stream is validated like every other port, which means: nil
// is an error, and the error names "Stream" so an operator can find the wiring
// line without reading this file.
//
// The harness deps are used as the "good" baseline, so this test also fails if
// harness.deps() stops wiring the streamer: a Deps that is valid everywhere else
// must be accepted with Stream set.
func TestDepsRequiresStreamer(t *testing.T) {
	good := newHarness().deps()
	if err := good.validate(); err != nil {
		t.Fatalf("test setup: harness deps() is invalid: %v", err)
	}

	bad := good
	bad.Stream = nil
	err := bad.validate()
	if err == nil {
		t.Fatal("validate() accepted a Deps with a nil Stream")
	}
	if !errors.Is(err, ErrMisconfigured) {
		t.Fatalf("err = %v, want it to wrap ErrMisconfigured", err)
	}
	if !strings.Contains(err.Error(), "Stream") {
		t.Fatalf("err = %v, want it to name the missing field %q", err, "Stream")
	}
}
