package tests

// Compile-time proof that the root facade keeps the public surface every
// external caller names: the type, the constructor, the sentinel, and the
// exported WaitBudget field (which the alias must preserve).

import (
	"testing"
	"time"

	"aiboxd/internal/adapters/outbound/runtime/kata"
	"aiboxd/internal/adapters/outbound/runtime/kata/guest"
)

func TestFacadeSurfaceIsUnchanged(t *testing.T) {
	var a *kata.Agent = kata.NewAgent(0)
	if a == nil {
		t.Fatal("kata.NewAgent(0) returned nil")
	}
	// WaitBudget is an exported field on the adapter and must stay reachable
	// through the facade.
	a.WaitBudget = 2 * time.Second
	if a.WaitBudget != 2*time.Second {
		t.Fatalf("WaitBudget round-trip = %v", a.WaitBudget)
	}
	// The facade type IS the guest type (an alias, not a wrapper), so a
	// *kata.Agent can be used where a *guest.Agent is expected.
	var g *guest.Agent = a
	if g != a {
		t.Fatal("kata.Agent is not an alias of guest.Agent")
	}
	// The sentinel is the same value on both sides.
	if kata.ErrStreamReadFailed == nil {
		t.Fatal("kata.ErrStreamReadFailed is nil")
	}
	if kata.ErrStreamReadFailed != guest.ErrStreamReadFailed {
		t.Fatal("kata.ErrStreamReadFailed is not guest.ErrStreamReadFailed")
	}
}
