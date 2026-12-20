package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/guest"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"strings"
	"testing"
)

// The resolver tests that need the ADAPTER — the payload builders' half lives
// in ../payload. Provision is the last hop before the wire, so the addresses
// must be asserted on the request kata-agent actually receives, not only on the
// value returned by the builder.

// TestProvisionSendsTheSpecResolvers is the last hop: the addresses reach the
// RPC the guest agent actually receives, carried on the GuestSpec.
//
// MUTATION: Provision dropping spec.DNS (e.g. calling a builder that still
// consults a package default) — the stub then sees the default instead of the
// spec's value.
func TestProvisionSendsTheSpecResolvers(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	spec := testGuestSpec()
	spec.DNS = []string{"203.0.113.9"}
	if err := a.Provision(withAgentTimeout(t), m, spec); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	req, ok := stub.last(t, "CreateSandbox").(*agentgrpc.CreateSandboxRequest)
	if !ok {
		t.Fatal("agent did not receive a CreateSandboxRequest")
	}
	if want := []string{"nameserver 203.0.113.9"}; len(req.GetDns()) != 1 || req.GetDns()[0] != want[0] {
		t.Fatalf("CreateSandboxRequest.Dns = %v, want %v from GuestSpec.DNS", req.GetDns(), want)
	}
}

// TestProvisionRefusesASpecWithoutResolvers: the refusal one hop earlier is
// still a refusal, not an empty Dns on the wire.
//
// MUTATION: provisioning a GuestSpec whose DNS is empty (ignoring the builder's
// error), which is how a caller that forgot to resolve the resolver gets a
// healthy-looking, DNS-less sandbox.
func TestProvisionRefusesASpecWithoutResolvers(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := guest.NewAgentWithOptions(agentTestGuestPort, guest.Options{})
	m := &testMachine{vsockPath: udsPath, network: testAttachment()}

	spec := testGuestSpec() // DNS deliberately empty
	spec.DNS = nil
	err := a.Provision(withAgentTimeout(t), m, spec)
	if err == nil {
		t.Fatal("Provision accepted a GuestSpec with no DNS and configured no resolver")
	}
	if !strings.Contains(err.Error(), "resolver") {
		t.Errorf("error %v does not say the resolver is what is missing", err)
	}
	if got := stub.methods(); len(got) != 0 {
		t.Fatalf("agent received %v after a rejected spec; nothing may be sent for a sandbox "+
			"that cannot resolve", got)
	}
}
