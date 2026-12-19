package network

import (
	"context"
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/ports"
)

// The uplink the tests pretend is the host's default route. A fixture, not a
// value the adapter knows: production reads it from `ip -4 route show default`.
const provenUplink = "eth0"

// egressAdapter builds an adapter whose firewall tool lookup is pinned, so no
// test depends on what the machine running it has installed.
func egressAdapter(t *testing.T, rec Runner, tool FirewallTool) *Network {
	t.Helper()
	var nilTool FirewallTool
	if tool != nilTool {
		t.Setenv("AIBOXD_TEST_FIREWALL", "required")
	}
	n := newAdapter(t, rec, func(c *Config) {
		if tool != nilTool {
			c.LookPath = func(name string) (string, error) {
				return "/usr/sbin/" + name, nil
			}
		}
	})
	return n
}

// uplinkRoute is what `ip -4 route show default` prints on a host whose
// default route leaves via provenUplink. egressRecording teaches the recorder
// to answer that query with it, since the adapter must READ the uplink rather
// than assume it.
const uplinkRoute = "default via 192.168.1.1 dev " + provenUplink + " proto dhcp metric 600"

// egressUplinkTo makes rec answer the default-route query.
func egressUplinkTo(rec *recorder) {
	inner := rec.respond
	rec.respond = func(c cmd, n int) ([]byte, error) {
		if inner != nil {
			if out, err := inner(c, n); !errors.Is(err, errNoOpinion) {
				return out, err
			}
		}
		if c.name == "ip" && hasPrefixArgs(c.args, "-4", "route", "show", "default") {
			return []byte(uplinkRoute + "\n"), nil
		}
		return nil, errNoOpinion
	}
}

// egressRecording attaches (recording the TAP sequence too) and then runs the
// egress step. It returns the egress attachment and a recorder index marking
// the FIRST command egress emitted, so assertions are not confused by Attach's
// five commands.
//
// It also teaches the recorder the two answers a REAL host gives that the plain
// default would get wrong:
//
//   - `iptables -C FORWARD ...` exits NON-ZERO for a rule that is not there.
//     The recorder's default is success, which would make the presence check
//     read as "already present" and suppress every insert, so the idempotency
//     mechanism would silently pass the sandbox while never installing a rule.
//     Here the check is answered from a filter table that tracks what the same
//     recording has inserted.
//   - a duplicate insert is not modelled: the tests that need the "already
//     present" answer drive it themselves (TestEgressDoesNotStackDuplicate...).
func egressRecording(t *testing.T, rec *recorder, tool FirewallTool) (ports.Attachment, int) {
	t.Helper()
	att := attachOK(t, rec)
	egressUplinkTo(rec)
	egressFilterTable(rec)
	start := len(rec.lines())
	n := egressAdapter(t, rec, tool)
	egress, err := n.Egress(context.Background(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}
	return egress, start
}

// egressFilterTable makes rec answer `iptables -C FORWARD` from a table that
// records the FORWARD inserts it has already seen, which is what a real host
// does. Without it the recorder's "no opinion => success" default answers every
// check with "the rule is already there".
//
// It also models the OTHER host answer Egress depends on: the proxy_arp read-back
// returns the value the preceding write just set. Egress VERIFIES that write by
// reading it back, so a recorder that answers every non-probe command with empty
// stdout models a namespace whose sysctl key does not resolve — which is the
// failure the verification exists to catch, not the state a successful Egress
// leaves behind. Teaching it here keeps the model in one place for the tests
// that build an egress host; egress_proxy_arp_verify_test.go drives the read-back
// itself, including every value that must fail.
func egressFilterTable(rec *recorder) {
	inner := rec.respond
	var present []string
	// key is the direction+subnet pair, e.g. "-s 10.0.0.0/30", independent of
	// whether the argv is the -C or the -I form.
	key := func(args []string) string {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-s" || args[i] == "-d" {
				return args[i] + " " + args[i+1]
			}
		}
		return ""
	}
	rec.respond = func(c cmd, n int) ([]byte, error) {
		if inner != nil {
			if out, err := inner(c, n); !errors.Is(err, errNoOpinion) {
				return out, err
			}
		}
		if c.name != "iptables" {
			return nil, errNoOpinion
		}
		switch {
		case hasPrefixArgs(c.args, "-w", "-C", "FORWARD"):
			k := key(c.args)
			for _, p := range present {
				if p == k {
					return nil, nil
				}
			}
			return nil, errors.New("iptables: Bad rule (does a matching rule exist in that chain?)")
		case hasPrefixArgs(c.args, "-w", "-I", "FORWARD"):
			present = append(present, key(c.args))
			return nil, nil
		}
		return nil, errNoOpinion
	}
	// The proxy_arp read-back, layered OUTSIDE the iptables switch above so it
	// answers regardless of which backend the test pinned. A real host returns
	// the value the write set, so the model returns 1.
	proxyARPAnswers(rec, "1")
}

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
	rec := &recorder{}
	att, start := egressRecording(t, rec, iptables{})
	ns := att.NetworkID
	lines := rec.lines()[start:]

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

	veth := rec.calls()[start+iVeth]
	if !hasPrefixArgs(veth.args, "link", "add", vethHostName(ns), "type", "veth", "peer", "name", vethGuestName(ns)) {
		t.Errorf("veth command = %q, want one end in the host namespace and the peer named for the netns", veth.line())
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
	rec := &recorder{}
	_, start := egressRecording(t, rec, iptables{})
	lines := rec.lines()[start:]

	idx := findIndex(lines, "-A POSTROUTING", "-j MASQUERADE")
	if idx < 0 {
		t.Fatalf("no MASQUERADE rule was appended; emitted:\n  %s", strings.Join(lines, "\n  "))
	}
	c := rec.calls()[start+idx]
	joined := strings.Join(c.args, " ")

	if !strings.Contains(joined, "-s "+wantedGuestNetwork(t, "sb-1")) {
		t.Errorf("MASQUERADE rule %q does not name the sandbox network %s; it would NAT traffic "+
			"that is not this sandbox's", c.line(), wantedGuestNetwork(t, "sb-1"))
	}
	if strings.Contains(joined, "-s 0.0.0.0/0") || !strings.Contains(joined, "-o "+provenUplink) {
		t.Errorf("MASQUERADE rule %q is not bound to the default uplink %s", c.line(), provenUplink)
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
	rec := &recorder{}
	_, start := egressRecording(t, rec, iptables{})
	lines := rec.lines()[start:]

	idx := findIndex(lines, "/proc/sys/net/ipv4/ip_forward")
	if idx < 0 {
		t.Fatalf("ip_forward was never written; emitted:\n  %s", strings.Join(lines, "\n  "))
	}
	c := rec.calls()[start+idx]
	if c.name != "sh" || !strings.Contains(strings.Join(c.args, " "), "> /proc/sys/net/ipv4/ip_forward") {
		t.Errorf("forwarding write = %q, want a shell redirect into the sysctl file", c.line())
	}
	if !strings.Contains(strings.Join(c.args, " "), "echo 1") {
		t.Errorf("forwarding write = %q, want it to write 1", c.line())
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
	rec := &recorder{}
	att := attachOK(t, rec)
	n := newAdapter(t, rec, func(c *Config) {
		c.LookPath = func(string) (string, error) { return "", errors.New("not found") }
	})
	before := len(rec.lines())

	_, err := n.Egress(context.Background(), att)
	if !errors.Is(err, ErrNoFirewallTool) {
		t.Fatalf("Egress with no firewall tool = %v, want ErrNoFirewallTool", err)
	}
	for _, want := range []string{"iptables", "nft"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name the missing tool %q", err, want)
		}
	}
	if got := rec.lines()[before:]; len(got) != 0 {
		t.Errorf("Egress touched the host before failing:\n  %s", strings.Join(got, "\n  "))
	}
}

// TestEgressPrefersNftWhenIptablesIsAbsent pins the tool detection.
//
// The mutation that reddens this: ignoring LookPath and always emitting
// iptables rules on a host that has only nft.
func TestEgressPrefersNftWhenIptablesIsAbsent(t *testing.T) {
	rec := &recorder{}
	att := attachOK(t, rec)
	egressUplinkTo(rec)
	proxyARPAnswers(rec, "1")
	before := len(rec.lines())

	n := newAdapter(t, rec, func(c *Config) {
		c.LookPath = func(name string) (string, error) {
			if name == "nft" || name == "sysctl" {
				return "/usr/sbin/" + name, nil
			}
			return "", errors.New("not found")
		}
	})
	if _, err := n.Egress(context.Background(), att); err != nil {
		t.Fatalf("Egress: %v", err)
	}
	emitted := strings.Join(rec.lines()[before:], "\n")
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
	rec := &recorder{}
	att := attachOK(t, rec)
	before := len(rec.lines())

	n := egressAdapter(t, rec, iptables{})
	egressUplinkTo(rec)
	rec.respond = func(c cmd, _ int) ([]byte, error) {
		if strings.Contains(c.line(), "-A POSTROUTING") {
			return nil, errors.New("iptables: Permission denied")
		}
		if c.name == "ip" && hasPrefixArgs(c.args, "-4", "route", "show", "default") {
			return []byte(uplinkRoute + "\n"), nil
		}
		return nil, errNoOpinion
	}
	_, err := n.Egress(context.Background(), att)
	if err == nil {
		t.Fatal("Egress returned nil after the masquerade rule failed")
	}

	after := rec.lines()[before:]
	joined := strings.Join(after, "\n")
	veth := vethHostName(att.NetworkID)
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
// rule and the veth, and the veth must go AFTER the netns: deleting the
// namespace first takes the in-namespace end with it, so the host-end
// delete is the one that still has work to do.
//
// The mutation that reddens this: deleting the namespace and TAP only (the
// pre-egress Detach), or deleting the veth before the netns.
func TestDetachReversesEgress(t *testing.T) {
	rec := &recorder{}
	att := attachOK(t, rec)
	egressUplinkTo(rec)
	egressFilterTable(rec)
	// The nat rule must be PRESENT at teardown for a `-D` to be emitted at all.
	// The recorder's default is a clean host (see recorder), so the presence
	// this test depends on is modelled here: a multiset that the append below
	// actually fills. On the old success-by-default fixture every `-C` answered
	// "present" whether or not anything had been installed, which is what made
	// a missing -A invisible.
	iptablesNatTable(rec)
	n := egressAdapter(t, rec, iptables{})
	att, err := n.Egress(context.Background(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}
	before := len(rec.lines())

	if err := n.Detach(context.Background(), att); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	after := rec.lines()[before:]

	iRule := findIndex(after, "-D POSTROUTING", wantedGuestNetwork(t, "sb-1"))
	iNS := findIndex(after, "ip netns del "+att.NetworkID)
	iVeth := findIndex(after, "ip link del "+vethHostName(att.NetworkID))
	for name, idx := range map[string]int{"rule delete": iRule, "netns delete": iNS, "veth delete": iVeth} {
		if idx < 0 {
			t.Fatalf("Detach never emitted the %s; emitted:\n  %s", name, strings.Join(after, "\n  "))
		}
	}
	if !(iRule < iVeth) {
		t.Errorf("rule delete (index %d) came after the veth delete (index %d); the rule names "+
			"the uplink and must be removed before the device it NATs", iRule, iVeth)
	}
	if !(iNS < iVeth) {
		t.Errorf("netns delete (index %d) came after the veth delete (index %d); the namespace "+
			"takes one end with it", iNS, iVeth)
	}
}

// TestDetachOfANonEgressAttachmentRunsNoFirewallCommand pins that teardown
// stays honest for an attachment that never got egress.
//
// Egress may legitimately be skipped on a path that failed before it, and a
// Detach that then ran `iptables -D` would emit an error for a rule that was
// never installed, turning a clean stop into a Failed sandbox.
//
// The mutation that reddens this: removing the `if !att.HostPeer` guard on the
// firewall teardown.
func TestDetachOfANonEgressAttachmentRunsNoFirewallCommand(t *testing.T) {
	rec := &recorder{}
	att := attachOK(t, rec)
	before := len(rec.lines())

	n := egressAdapter(t, rec, iptables{})
	if err := n.Detach(context.Background(), att); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	joined := strings.Join(rec.lines()[before:], "\n")
	if strings.Contains(joined, "iptables") || strings.Contains(joined, "-D POSTROUTING") {
		t.Errorf("Detach ran firewall commands for an attachment that never had egress:\n  %s", joined)
	}
	if strings.Contains(joined, "ip link del "+vethHostName(att.NetworkID)) {
		t.Errorf("Detach deleted a veth that was never created:\n  %s", joined)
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
	rec := &recorder{}
	att := attachOK(t, rec)
	egressUplinkTo(rec)
	proxyARPAnswers(rec, "1")
	n := egressAdapter(t, rec, iptables{})

	got, err := n.Egress(context.Background(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}
	if got.HostPeer != vethHostName(att.NetworkID) {
		t.Errorf("attachment HostPeer = %q, want %q", got.HostPeer, vethHostName(att.NetworkID))
	}
	wantPeer := wantSubnetFor(t, att.NetworkID).HostVethIP
	if got.HostPeerIP != wantPeer {
		t.Errorf("attachment HostPeerIP = %q, want the derived host veth address %q", got.HostPeerIP, wantPeer)
	}
	if got.NetworkID != att.NetworkID || got.TAP != att.TAP {
		t.Errorf("Egress changed the attachment it was given: %+v", got)
	}

	// Determinism, so a restart-time sweep and a live Detach agree.
	again, err := n.Egress(context.Background(), att)
	if err != nil {
		t.Fatalf("Egress (second call): %v", err)
	}
	if again.HostPeer != got.HostPeer {
		t.Errorf("Egress is not deterministic: %q then %q", got.HostPeer, again.HostPeer)
	}
}

// TestVethNamesFitIFNAMSIZ pins the one kernel limit the veth names must
// respect. A name over 15 bytes is rejected by `ip link add` with "exceeds the
// maximum name length", which would fail every attach for a long sandbox id.
//
// The mutation that reddens this: `"veth-" + sandboxID` with no fitting.
func TestVethNamesFitIFNAMSIZ(t *testing.T) {
	long := "sandbox-" + strings.Repeat("a", 60)
	for _, n := range []string{vethHostName(long), vethGuestName(long)} {
		if len(n) > TapNameMaxLen {
			t.Errorf("veth name %q is %d bytes; IFNAMSIZ allows %d", n, len(n), TapNameMaxLen)
		}
	}
	// Both ends live in ONE namespace when Attach used a netns name; two
	// sandboxes must still never collide on the host side.
	if vethHostName("sb-1") == vethHostName("sb-2") {
		t.Error("vethHostName ignores the sandbox id")
	}
	if vethHostName("sb-1") == vethGuestName("sb-1") {
		t.Error("the two ends of one veth have the same name")
	}
}
