package tests

import (
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
)

// TestDepsRequiresStreamer pins the validation of the streaming exec port.
//
// The rule belongs to internal/domain/command, not to sandbox.Deps: Stream is the port
// the command verbs start a streamed process through, and the lifecycle use cases
// cannot reach it. So the type under test is command.Deps, which EMBEDS
// sandbox.Deps and adds Stream and Control.
//
// Validate exists so a half-wired sandbox.Deps fails at composition-root time, with a
// message naming the missing field, rather than panicking later on the first
// streamed command. A nil Stream is an error, and the error names "Stream" so an
// operator can find the wiring line without reading this file.
//
// The harness deps are used as the "good" baseline, so this test also fails if the
// harness stops wiring the streamer: a sandbox.Deps that is valid everywhere else must be
// accepted with Stream set.
func TestDepsRequiresStreamer(t *testing.T) {
	h := newSupport()
	good := command.Deps{Deps: h.deps(), Stream: h.stream, Control: h.agent}
	if err := good.Validate(); err != nil {
		t.Fatalf("test setup: harness deps are invalid: %v", err)
	}

	bad := good
	bad.Stream = nil
	err := bad.Validate()
	if err == nil {
		t.Fatal("Validate accepted a sandbox.Deps with a nil Stream")
	}
	if !errors.Is(err, command.ErrMisconfigured) {
		t.Fatalf("err = %v, want it to wrap command.ErrMisconfigured", err)
	}
	if !strings.Contains(err.Error(), "Stream") {
		t.Fatalf("err = %v, want it to name the missing field %q", err, "Stream")
	}

	// And the lifecycle half is still validated through the embed: a nil Runtime
	// is reported by sandbox.Deps.Validate, not silently accepted because the
	// command half was complete.
	noRuntime := good
	noRuntime.Runtime = nil
	if err := noRuntime.Validate(); !errors.Is(err, sandbox.ErrMisconfigured) {
		t.Fatalf("Validate with a nil Runtime = %v, want sandbox.ErrMisconfigured", err)
	}
	if err := noRuntime.Validate(); err == nil || !strings.Contains(err.Error(), "Runtime") {
		t.Fatalf("Validate with a nil Runtime = %v, want it to name %q", err, "Runtime")
	}

	// Control is a second name for the same adapter, and a nil one would reach
	// Control.Exec on the first command, so it is validated too.
	noControl := good
	noControl.Control = nil
	if err := noControl.Validate(); !errors.Is(err, command.ErrMisconfigured) {
		t.Fatalf("Validate with a nil Control = %v, want command.ErrMisconfigured", err)
	}

	// Compile-time proof that the fakes still satisfy the two command ports the
	// harness passes.
	var (
		_ command.ExecStreamer = (*fake.Streamer)(nil)
		_ command.GuestAgent   = (*fake.Agent)(nil)
	)
}
