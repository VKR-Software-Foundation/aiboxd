package tests

import (
	"context"
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/domain/sandbox"
)

// A request that can never produce a legal sandbox must be refused before the
// first side effect. These tests state that for the input that matters most: the
// sandbox's own name, which becomes a directory, a jail directory and part of
// every host name derived from it.

// TestCreateInvalidNameRefusedBeforeAnySideEffect: "." and ".." are directory
// names, not sandbox names, and an overlong name overruns every path and map key
// it is copied into. Each is the client's mistake, and none of them may reach
// Materialize, the network or the runtime.
func TestCreateInvalidNameRefusedBeforeAnySideEffect(t *testing.T) {
	long := strings.Repeat("a", sandbox.MaxSandboxIDLen+1)
	tests := []struct{ name, id string }{
		{name: "empty", id: " "},
		{name: "dot", id: "."},
		{name: "dotdot", id: ".."},
		{name: "too-long", id: long},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newSupport()
			cmd := validCreateCommand()
			cmd.ID = tc.id

			sb, err := h.creater().CreateSandbox(context.Background(), cmd)
			if !errors.Is(err, sandbox.ErrInvalidID) {
				t.Fatalf("sandbox.CreateSandbox(%q) = %v, want sandbox.ErrInvalidID", tc.id, err)
			}
			if sb != nil {
				t.Fatalf("sandbox.CreateSandbox returned aggregate %q for a refused name", sb.ID())
			}
			if got := h.calls(); len(got) != 0 {
				t.Fatalf("a refused name performed side effects: %v", got)
			}
			if ids := h.repo.IDs(); len(ids) != 0 {
				t.Fatalf("repo ids = %v, want none", ids)
			}
		})
	}
}

// TestCreateInvalidEnvRefusedBeforeAnySideEffect: an env KEY outside
// [A-Za-z_][A-Za-z0-9_]* is refused before the first side effect, so the
// aggregate and the repo stay untouched.
func TestCreateInvalidEnvRefusedBeforeAnySideEffect(t *testing.T) {
	h := newSupport()
	cmd := validCreateCommand()
	cmd.Env = map[string]string{"A B": "v"}

	sb, err := h.creater().CreateSandbox(context.Background(), cmd)
	if !errors.Is(err, sandbox.ErrInvalidEnv) {
		t.Fatalf("CreateSandbox(invalid env) = %v, want ErrInvalidEnv", err)
	}
	if sb != nil {
		t.Fatalf("CreateSandbox returned aggregate %q for a refused env", sb.ID())
	}
	if got := h.calls(); len(got) != 0 {
		t.Fatalf("a refused env performed side effects: %v", got)
	}
	if ids := h.repo.IDs(); len(ids) != 0 {
		t.Fatalf("repo ids = %v, want none", ids)
	}
}

// TestCreateNameAtTheLimitIsAccepted: the bound must not refuse a name the
// jailer and every path validator accept.
func TestCreateNameAtTheLimitIsAccepted(t *testing.T) {
	h := newSupport()
	cmd := validCreateCommand()
	cmd.ID = strings.Repeat("a", sandbox.MaxSandboxIDLen)

	sb, err := h.creater().CreateSandbox(context.Background(), cmd)
	if err != nil {
		t.Fatalf("sandbox.CreateSandbox with a %d-character name: %v", sandbox.MaxSandboxIDLen, err)
	}
	if sb.ID() != cmd.ID {
		t.Fatalf("id = %q, want %q", sb.ID(), cmd.ID)
	}
}

// TestResumeInvalidNameRefused: resume names an existing sandbox, so an id the
// domain refuses names nothing — and it takes no lock and touches no disk.
func TestResumeInvalidNameRefused(t *testing.T) {
	h := newSupport()
	for _, id := range []string{"..", strings.Repeat("a", sandbox.MaxSandboxIDLen+1)} {
		_, err := h.newResumer(sandbox.NewRepo()).ResumeSandbox(context.Background(), sandbox.ResumeCommand{
			ID: id, DNS: []string{"203.0.113.9"},
		})
		if !errors.Is(err, sandbox.ErrInvalidID) {
			t.Fatalf("sandbox.ResumeSandbox(%q) = %v, want sandbox.ErrInvalidID", id, err)
		}
	}
	if got := h.calls(); len(got) != 0 {
		t.Fatalf("a refused resume performed side effects: %v", got)
	}
}
