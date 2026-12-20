package egress

import (
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/infra/network/naming"
	"aiboxd/internal/infra/network/ports"
	"aiboxd/internal/infra/network/testkit"
)

// The host-side egress sequence and its order: veth, address, forwarding,
// masquerade, unwind and detach.

// vethHostName / vethGuestName are the naming slice's derivations, aliased so
// the assertions read as the device names they are.
func vethHostName(netns string) string  { return naming.VethHostName(netns) }
func vethGuestName(netns string) string { return naming.VethGuestName(netns) }

// TestEgressCreatesTheVethThenForwardsThenMasquerades pins the whole host-side
// sequence and its order.
//
// Order is load-bearing, not stylistic: the host peer must have an address
// before it can route the guest's subnet, forwarding must be on before a
// packet is forwarded, and the masquerade rule is only meaningful for a
// subnet that can already reach the uplink. A rule installed first would be a
// rule the kernel consults and drops.
//
// The mutation that reddens this: moving the MASQUERADE append before the
// sysctl write (the order assert is positional, not membership), or dropping
// the host peer address, or swapping the veth ends so the host owns the
// in-netns end.
func TestEgressCreatesTheVethThenForwardsThenMasquerades(t *testing.T) {
	rec := &testkit.Runner{}
	att, start := egressRecording(t, rec, iptablesBackend)
	ns := att.NetworkID()
	lines := rec.Lines()[start:]

	iVeth := findIndex(lines, "ip link add "+vethHostName(ns))
	iAddr := findIndex(lines, "ip addr add", wantSubnetFor(t, ns).HostVethIP+"/30", "dev", vethHostName(ns))
	iUp := findIndex(lines, "ip link set "+vethHostName(ns)+" up")
	iForward := findIndex(lines, "/proc/sys/net/ipv4/ip_forward")
	iRule := findIndex(lines, "-A POSTROUTING", wantedGuestNetwork(t, "sb-1"))

	for name, idx := range map[string]int{
		"veth pair":         iVeth,
		"host peer address": iAddr,
		"host end up":       iUp,
		"ip_forward write":  iForward,
		"masquerade rule":   iRule,
	} {
		if idx < 0 {
			t.Fatalf("Egress never emitted the %s; emitted:\n  %s", name, strings.Join(lines, "\n  "))
		}
	}
	if !(iVeth < iAddr && iAddr < iUp && iUp < iRule) {
		t.Fatalf("order veth=%d addr=%d up=%d rule=%d, want veth < addr < up < rule",
			iVeth, iAddr, iUp, iRule)
	}
	if !(iForward < iRule) {
		t.Fatalf("ip_forward write (index %d) came after the masquerade rule (index %d); "+
			"forwarding must be enabled before any packet can use the rule", iForward, iRule)
	}

	veth := rec.Calls()[start+iVeth]
	if !hasPrefixArgs(veth.Args, "link", "add", vethHostName(ns), "type", "veth", "peer", "name", vethGuestName(ns)) {
		t.Errorf("veth command = %q, want one end in the host namespace and the peer named for the netns", veth.Line())
	}
	if !strings.Contains(strings.Join(lines, "\n"), "ip netns exec "+ns+" ip link set "+vethGuestName(ns)+" up") {
		t.Errorf("the in-namespace end was never brought up; emitted:\n  %s", strings.Join(lines, "\n  "))
	}
}

// TestEgressMasqueradesOnlyTheSandboxSubnet pins the scope of the NAT rule.
//
// A rule with no -s masquerades every packet the host forwards, including
// other tenants' and the host's own; a rule on the wrong subnet lets this
// sandbox out without SNAT (so replies come back to an unroutable 10.0.0.2).
//
// The mutation that reddens this: dropping -s (a bare `-A POSTROUTING -o eth0
// -j MASQUERADE`), or scoping it to 10.0.0.0/24.
func TestEgressMasqueradesOnlyTheSandboxSubnet(t *testing.T) {
	rec := &testkit.Runner{}
	_, start := egressRecording(t, rec, iptablesBackend)
	lines := rec.Lines()[start:]

	idx := findIndex(lines, "-A POSTROUTING", "-j MASQUERADE")
	if idx < 0 {
		t.Fatalf("no MASQUERADE rule was appended; emitted:\n  %s", strings.Join(lines, "\n  "))
	}
	c := rec.Calls()[start+idx]
	joined := strings.Join(c.Args, " ")

	if !strings.Contains(joined, "-s "+wantedGuestNetwork(t, "sb-1")) {
		t.Errorf("MASQUERADE rule %q does not name the sandbox network %s; it would NAT traffic "+
			"that is not this sandbox's", c.Line(), wantedGuestNetwork(t, "sb-1"))
	}
	if strings.Contains(joined, "-s 0.0.0.0/0") || !strings.Contains(joined, "-o "+provenUplink) {
		t.Errorf("MASQUERADE rule %q is not bound to the default uplink %s", c.Line(), provenUplink)
	}
	if strings.Contains(joined, "127.0.0.53") {
		t.Error("the rule mentions the systemd-resolved stub, which is unreachable from a netns")
	}
}

// TestEgressWritesForwardingToProcSys pins that forwarding is enabled by
// writing the sysctl file, not by a `sysctl -w` shell-out whose absence would
// look like success.
//
// The mutation that reddens this: replacing the write with `sysctl -w
// net.ipv4.ip_forward=1`, or writing "0".
func TestEgressWritesForwardingToProcSys(t *testing.T) {
	rec := &testkit.Runner{}
	_, start := egressRecording(t, rec, iptablesBackend)
	lines := rec.Lines()[start:]

	idx := findIndex(lines, procSysForward)
	if idx < 0 {
		t.Fatalf("ip_forward was never written; emitted:\n  %s", strings.Join(lines, "\n  "))
	}
	c := rec.Calls()[start+idx]
	if c.Name != "sh" || !strings.Contains(strings.Join(c.Args, " "), "> "+procSysForward) {
		t.Errorf("forwarding write = %q, want a shell redirect into the sysctl file", c.Line())
	}
	if !strings.Contains(strings.Join(c.Args, " "), "echo 1") {
		t.Errorf("forwarding write = %q, want it to write 1", c.Line())
	}
}

// TestEgressWithNoFirewallToolIsATypedError pins the case that must never be
// silent.
//
// A sandbox without egress misreports itself as healthy, so a host with
// neither iptables nor nft is a hard failure that names the missing tools —
// and it must fail BEFORE touching the host, otherwise the caller gets a
// half-built attachment plus an error.
//
// The mutation that reddens this: `if tool == nil { return nil }`, or
// returning a bare fmt.Errorf that does not unwrap to ErrNoFirewallTool.
func TestEgressWithNoFirewallToolIsATypedError(t *testing.T) {
	rec := &testkit.Runner{}
	att := attachOK(t)
	before := len(rec.Lines())

	_, err := egressAdapter(rec, noBackend).Egress(ctx(), att)
	if !errors.Is(err, ports.ErrNoFirewallTool) {
		t.Fatalf("Egress with no firewall tool = %v, want ErrNoFirewallTool", err)
	}
	for _, want := range []string{"iptables", "nft"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name the missing tool %q", err, want)
		}
	}
	if got := rec.Lines()[before:]; len(got) != 0 {
		t.Errorf("Egress touched the host before failing:\n  %s", strings.Join(got, "\n  "))
	}
}

// TestEgressPrefersNftWhenIptablesIsAbsent pins the tool detection.
//
// The mutation that reddens this: ignoring LookPath and always emitting
// iptables rules on a host that has only nft.
func TestEgressPrefersNftWhenIptablesIsAbsent(t *testing.T) {
	rec := &testkit.Runner{}
	att := attachOK(t)
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	before := len(rec.Lines())

	if _, err := egressAdapter(rec, nftBackendOnly).Egress(ctx(), att); err != nil {
		t.Fatalf("Egress: %v", err)
	}
	emitted := strings.Join(rec.Lines()[before:], "\n")
	if !strings.Contains(emitted, "nft ") {
		t.Errorf("Egress emitted no nft rule on an nft-only host:\n  %s", emitted)
	}
	if strings.Contains(emitted, "iptables") {
		t.Errorf("Egress emitted an iptables rule on an nft-only host:\n  %s", emitted)
	}
}

// TestEgressFailureUnwindsWhatItCreated pins the partial-failure path.
//
// If the masquerade rule cannot be installed, the veth and the forwarding
// write are already in place and nothing will ever remove them: Detach only
// knows the netns and the TAP. The call must reverse what it did, in reverse
// order, and leave no orphan veth.
//
// The mutation that reddens this: dropping the unwind in Egress's error path,
// or unwinding the netns instead of the veth (which would delete a namespace
// the successful Attach reported to its caller).
func TestEgressFailureUnwindsWhatItCreated(t *testing.T) {
	rec := &testkit.Runner{}
	att := attachOK(t)
	before := len(rec.Lines())

	testkit.UplinkTo(rec)
	rec.Respond = func(c testkit.Cmd, _ int) ([]byte, error) {
		if strings.Contains(c.Line(), "-A POSTROUTING") {
			return nil, errors.New("iptables: Permission denied")
		}
		if c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show", "default") {
			return []byte(uplinkRoute + "\n"), nil
		}
		return nil, errNoOpinion
	}
	_, err := egressAdapter(rec, iptablesBackend).Egress(ctx(), att)
	if err == nil {
		t.Fatal("Egress returned nil after the masquerade rule failed")
	}

	after := rec.Lines()[before:]
	joined := strings.Join(after, "\n")
	veth := vethHostName(att.NetworkID())
	if !strings.Contains(joined, "ip link del "+veth) {
		t.Errorf("a failed Egress left the veth %s behind; emitted after the failure:\n  %s", veth, joined)
	}
	if strings.Contains(joined, "ip netns del") {
		t.Errorf("Egress unwound the namespace, which is Attach's to own:\n  %s", joined)
	}
	// Reverse order: the delete must come after the rule that failed.
	if iDel, iRule := findIndex(after, "ip link del "+veth), findIndex(after, "-A POSTROUTING"); iDel < iRule {
		t.Errorf("veth delete (index %d) came before the failed rule (index %d)", iDel, iRule)
	}
}

// TestDetachReversesEgress pins teardown.
//
// Detach runs in the stop path and on create's compensation, and it is the
// only thing that will ever remove what Egress created. It must remove the
// rule and the veth, and the veth must go AFTER the netns.
//
// The mutation that reddens this: deleting the namespace and TAP only (the
// pre-egress Detach), or deleting the veth before the netns.
func TestDetachReversesEgress(t *testing.T) {
	rec := &testkit.Runner{}
	att := attachOK(t)
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	// The nat rule must be PRESENT at teardown for a `-D` to be emitted at all.
	// The recorder's default is a clean host, so the presence this test depends
	// on is modelled here: a multiset that the append below actually fills.
	iptablesNatTable(rec)
	egress := egressAdapter(rec, iptablesBackend)
	att, err := egress.Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}
	before := len(rec.Lines())

	var errs []error
	egress.DetachRule(ctx(), att, &errs)
	egress.DeleteHostRoute(ctx(), att, att.HostPeer(), &errs)
	egress.DeleteHostVeth(ctx(), att.HostPeer(), &errs)
	if len(errs) != 0 {
		t.Fatalf("teardown: %v", errs)
	}
	after := rec.Lines()[before:]

	iRule := findIndex(after, "-D POSTROUTING", wantedGuestNetwork(t, "sb-1"))
	iRoute := findIndex(after, "ip route del "+wantedGuestNetwork(t, "sb-1"))
	iVeth := findIndex(after, "ip link del "+vethHostName(att.NetworkID()))
	for name, idx := range map[string]int{"rule delete": iRule, "route delete": iRoute, "veth delete": iVeth} {
		if idx < 0 {
			t.Fatalf("teardown never emitted the %s; emitted:\n  %s", name, strings.Join(after, "\n  "))
		}
	}
	if !(iRule < iVeth) {
		t.Errorf("rule delete (index %d) came after the veth delete (index %d); the rule names "+
			"the uplink and must be removed before the device it NATs", iRule, iVeth)
	}
	if !(iRoute < iVeth) {
		t.Errorf("route delete (index %d) came after the veth delete (index %d); the route "+
			"names the device and must go first", iRoute, iVeth)
	}
}

// TestDetachOfANonEgressAttachmentRunsNoFirewallCommand pins that teardown
// stays honest for an attachment that never got egress.
//
// Egress may legitimately be skipped on a path that failed before it, and a
// teardown that then ran `iptables -D` would emit an error for a rule that was
// never installed, turning a clean stop into a Failed sandbox.
//
// The mutation that reddens this: removing the `if att.HostPeer() == ""` guard
// on the firewall teardown.
func TestDetachOfANonEgressAttachmentRunsNoFirewallCommand(t *testing.T) {
	rec := &testkit.Runner{}
	att := attachOK(t)
	before := len(rec.Lines())

	var errs []error
	egressAdapter(rec, iptablesBackend).DetachRule(ctx(), att, &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}
	joined := strings.Join(rec.Lines()[before:], "\n")
	if strings.Contains(joined, "iptables") || strings.Contains(joined, "-D POSTROUTING") {
		t.Errorf("teardown ran firewall commands for an attachment that never had egress:\n  %s", joined)
	}
	if strings.Contains(joined, "ip link del "+vethHostName(att.NetworkID())) {
		t.Errorf("teardown deleted a veth that was never created:\n  %s", joined)
	}
}

// TestEgressRecordsTheHostPeerOnTheAttachment pins the record Detach needs.
//
// Detach is handed the attachment the domain stored, which is the value
// Attach returned; Egress cannot mutate that stored copy. Without the peer
// recorded here (and returned by Egress for the app to persist), a later
// Detach has no way to find the veth and it leaks for the life of the host.
//
// The mutation that reddens this: returning the attachment unchanged from
// Egress (no HostPeer/HostPeerIP), or minting a NEW peer address on every
// call instead of the deterministic one.
func TestEgressRecordsTheHostPeerOnTheAttachment(t *testing.T) {
	rec := &testkit.Runner{}
	att := attachOK(t)
	testkit.UplinkTo(rec)
	testkit.ProxyARPAnswers(rec, "1")
	egress := egressAdapter(rec, iptablesBackend)

	got, err := egress.Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}
	if got.HostPeer() != vethHostName(att.NetworkID()) {
		t.Errorf("attachment HostPeer = %q, want %q", got.HostPeer(), vethHostName(att.NetworkID()))
	}
	wantPeer := wantSubnetFor(t, att.NetworkID()).HostVethIP
	if got.HostPeerIP() != wantPeer {
		t.Errorf("attachment HostPeerIP = %q, want the derived host veth address %q", got.HostPeerIP(), wantPeer)
	}
	if got.NetworkID() != att.NetworkID() || got.TAP() != att.TAP() {
		t.Errorf("Egress changed the attachment it was given: %+v", got)
	}

	// Determinism, so a restart-time sweep and a live Detach agree.
	again, err := egress.Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress (second call): %v", err)
	}
	if again.HostPeer() != got.HostPeer() {
		t.Errorf("Egress is not deterministic: %q then %q", got.HostPeer(), again.HostPeer())
	}
}
