package tests

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// TestCreateSandboxCarriesTheResolversToTheGuest is the middle hop of the
// resolver chain: the operator's -dns (resolved once at startup) reaches the
// sandbox.GuestSpec the agent provisions with.
//
// MUTATION: dropping DNS from the sandbox.GuestSpec literal in provision — the
// spec then carries no resolver, the kata adapter refuses it, and this test
// reddens on the propagated error before its own assertion. It is the hop that
// made -gid-policy inert the first time it was threaded (a flag parsed,
// validated and never passed on).
func TestCreateSandboxCarriesTheResolversToTheGuest(t *testing.T) {
	h := newSupport()
	cmd := validCreateCommand()
	cmd.DNS = []string{"203.0.113.9", "198.51.100.7"}

	if _, err := h.creater().CreateSandbox(context.Background(), cmd); err != nil {
		t.Fatalf("sandbox.CreateSandbox: %v", err)
	}
	specs := h.agent.Specs()
	if len(specs) != 1 {
		t.Fatalf("provision specs = %d, want 1", len(specs))
	}
	if !reflect.DeepEqual(specs[0].DNS, cmd.DNS) {
		t.Fatalf("spec.DNS = %v, want the command's %v", specs[0].DNS, cmd.DNS)
	}
}

// TestCreateSandboxFailsBeforeBootingWithoutResolvers is the fail-closed half:
// a command with no resolvers must fail the create BEFORE anything boots,
// instead of producing a Ready sandbox whose guest cannot resolve.
//
// MUTATION: defaulting an empty DNS to a public resolver (the pre-change
// design), or discovering the problem only in the guest. Either way the create
// succeeds, Boot has run, and this reddens — a sandbox that cannot resolve must
// not reach the point of being booted.
func TestCreateSandboxFailsBeforeBootingWithoutResolvers(t *testing.T) {
	h := newSupport()
	cmd := validCreateCommand()
	cmd.DNS = nil

	_, err := h.creater().CreateSandbox(context.Background(), cmd)
	if err == nil {
		t.Fatal("sandbox.CreateSandbox made a sandbox with no resolver configured; every name lookup " +
			"in it fails with \"bad address\"")
	}
	if !strings.Contains(err.Error(), "dns") {
		t.Errorf("error %v does not name the resolver; the operator's fix is to pass -dns", err)
	}
	for _, call := range h.calls() {
		if strings.HasPrefix(call, "artifact.") || call == "network.Attach" || call == "runtime.Boot" {
			t.Fatalf("calls after the missing resolver: %v; the refusal must come before any "+
				"side effect", h.calls())
		}
	}
}
