package kata

import (
	"net"
	"strings"
	"testing"

	agentgrpc "aiboxd/internal/adapters/kata/protocols/grpc"
)

// The tests here pin the DELIVERY half of the resolver: whatever addresses the
// composition root resolved (-dns, AIBOXD_DNS, or the host's resolv.conf) must
// reach CreateSandboxRequest.Dns as complete resolv.conf directives, on the
// SANDBOX's own request and not on a shared default.
//
// What is deliberately NOT here: where those addresses come from. Choosing them
// is a host and deployment decision (cmd/aiboxd), and a package that also read
// /etc/resolv.conf would be deciding that twice.

// TestCreateSandboxCarriesTheResolversItWasGiven is the fix for the hardcoded
// resolver.
//
// MUTATION: going back to a package-level default (the old
// resolverEntries()/publicResolver pair) — the Dns list then holds 1.1.1.1 (or
// whatever the constant says) instead of the addresses passed in, and both
// assertions below redden.
func TestCreateSandboxCarriesTheResolversItWasGiven(t *testing.T) {
	entries := []string{"203.0.113.9", "198.51.100.7"}
	req := CreateSandbox("sb-1", "kata-demo", entries...)

	want := []string{"nameserver 203.0.113.9", "nameserver 198.51.100.7"}
	if len(req.Dns) != len(want) {
		t.Fatalf("Dns = %v, want %v: the agent writes these verbatim to the guest's "+
			"resolv.conf", req.Dns, want)
	}
	for i := range want {
		if req.Dns[i] != want[i] {
			t.Errorf("Dns[%d] = %q, want %q (order is the guest's fallback order)", i, req.Dns[i], want[i])
		}
	}
	if strings.Contains(strings.Join(req.Dns, " "), "1.1.1.1") {
		t.Error("Dns still carries the old hardcoded 1.1.1.1; the resolver is the caller's " +
			"decision now")
	}
}

// TestCreateSandboxCopiesTheResolverList: a caller that mutates the slice it
// passed cannot change what a request built afterwards (or the caller's own
// slice) contains.
//
// MUTATION: storing the caller's slice directly — mutating `entries` then shows
// up in `req.Dns`, and mutating the request shows up in `entries`.
func TestCreateSandboxCopiesTheResolverList(t *testing.T) {
	entries := []string{"203.0.113.9"}
	req := CreateSandbox("sb-1", "kata-demo", entries...)

	entries[0] = "198.51.100.7"
	if req.Dns[0] != "nameserver 203.0.113.9" {
		t.Fatalf("Dns = %v after the caller mutated its slice; the request must own its copy",
			req.Dns)
	}
	if entries[0] != "198.51.100.7" {
		t.Fatalf("the caller's slice is %v after the builder copied it; the two must not "+
			"share storage in either direction", entries)
	}
}

// TestCreateSandboxRefusesToBuildWithoutAResolver: an empty resolver list is a
// builder error, not an empty Dns list.
//
// MUTATION: returning a request with no Dns for every caller — the sandbox then
// boots Ready with no resolv.conf and fails at the first name lookup, which is
// precisely the original defect.
func TestCreateSandboxRefusesToBuildWithoutAResolver(t *testing.T) {
	_, err := CreateSandboxChecked("sb-1", "kata-demo", nil)
	if err == nil {
		t.Fatal("CreateSandboxChecked accepted no resolver; a guest with an empty Dns list " +
			"fails every name lookup with \"bad address\"")
	}
	if !strings.Contains(err.Error(), "resolver") {
		t.Errorf("error %q does not say what is missing", err)
	}
}

// TestProvisionSendsTheSpecResolvers is the last hop: the addresses reach the
// RPC the guest agent actually receives, carried on the GuestSpec.
//
// MUTATION: Provision dropping spec.DNS (e.g. calling a builder that still
// consults a package default) — the stub then sees the default instead of the
// spec's value.
func TestProvisionSendsTheSpecResolvers(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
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

// TestProvisionRefusesASpecWithoutResolvers: the same refusal one hop earlier is
// still a refusal, not an empty Dns on the wire.
//
// MUTATION: provisioning a GuestSpec whose DNS is empty (ignoring the builder's
// error), which is how a caller that forgot to resolve the resolver gets a
// healthy-looking, DNS-less sandbox.
func TestProvisionRefusesASpecWithoutResolvers(t *testing.T) {
	stub := newTestAgent()
	udsPath, _ := startAgentMuxer(t, stub)
	a := NewAgent(agentTestGuestPort)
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

// TestResolverEntriesAreCompleteDirectives pins the one thing the mechanism got
// right: each entry is a whole resolv.conf line, because kata-agent joins the
// list verbatim and adds no keyword.
//
// MUTATION: emitting bare addresses ("203.0.113.9"), which the guest writes as a
// line with no directive and ignores.
func TestResolverEntriesAreCompleteDirectives(t *testing.T) {
	for _, entry := range resolverEntries([]string{"203.0.113.9", "198.51.100.7"}) {
		fields := strings.Fields(entry)
		if len(fields) != 2 || fields[0] != "nameserver" {
			t.Errorf("entry %q is not a complete `nameserver <ip>` directive", entry)
		}
		if net.ParseIP(fields[1]) == nil {
			t.Errorf("entry %q names something that is not an IP", entry)
		}
	}
	// Resolvers are passed through verbatim: no loopback filtering, no
	// rewriting. That decision belongs to the caller, and a silent filter here
	// would let a rejected value reach the guest as "no resolver".
	if got := resolverEntries([]string{guestNameserverLoopback.String()}); len(got) != 1 ||
		got[0] != "nameserver "+guestNameserverLoopback.String() {
		t.Errorf("resolverEntries rewrote its input: %v", got)
	}
	// The loopback the guest cannot reach is 127.0.0.0/8, and the stub named in
	// every refusal message is a member of it: the constant and the operator's
	// message must describe the same network.
	if !guestNameserverLoopback.IsLoopback() {
		t.Errorf("guestNameserverLoopback = %v is not a loopback address", guestNameserverLoopback)
	}
	if stub := net.ParseIP("127.0.0.53"); stub == nil || !guestNameserverLoopback.Equal(net.IPv4(127, 0, 0, 0)) {
		t.Errorf("systemd-resolved's stub %v is not covered by %v", stub, guestNameserverLoopback)
	}
}
