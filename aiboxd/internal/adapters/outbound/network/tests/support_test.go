package tests

import (
	"aiboxd/internal/adapters/outbound/network/egress"
	"aiboxd/internal/adapters/outbound/network/firewall"
	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"aiboxd/internal/domain/sandbox/model"
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"
)

// This file holds the fixtures every egress test shares. The runner and the two
// host models live in testkit so the root adapter's tests use the same ones; what
// is here is the slice's own glue: how to build an Egress, how to build the
// attachment Egress expects, and the derivations the assertions compute their
// expectations from.

// Proven values from demo/jailer-net/run.sh, shared by the attach, detach, naming and reconcile suites.
const (
	provenNetNS   = "jn-demo"
	provenTAP     = "tap0"
	provenGuestIP = "10.0.0.2"
	provenHostIP  = "10.0.0.1"
	provenPrefix  = 30
	provenMAC     = "aa:fc:00:00:00:01"
	provenUID     = 1000
	provenGID     = 1000
)

// vethHostName and vethGuestName are the naming slice's derivations, aliased so
// the assertions read as the device names they are.
func vethHostName(netns string) string  { return naming.VethHostName(netns) }
func vethGuestName(netns string) string { return naming.VethGuestName(netns) }

// errNoOpinion is testkit's "not my command" sentinel, aliased so the response
// funcs below read like the production code they stand in for.
var errNoOpinion = testkit.ErrNoOpinion

// assertNoBodyMatchDelete fails when any recorded line is the `nft delete
// rule ... <body>` form. nft 1.1.x requires a handle and answers the body form
// with "syntax error, unexpected ip, expecting handle", so such a line is a
// delete that removes nothing and burns the convergence loop's bound.
func assertNoBodyMatchDelete(t *testing.T, lines []string) {
	t.Helper()
	for _, l := range lines {
		args := strings.Fields(l)
		if len(args) < 3 || args[0] != "nft" || args[1] != "delete" || args[2] != "rule" {
			continue
		}
		if len(args) <= nftRuleWords {
			continue
		}
		t.Errorf("emitted the body-match delete %q; nft requires `nft delete rule ip aiboxd "+
			"<chain> handle <N>` and rejects a body match, so this removes nothing", l)
	}
}

// nftRuleWords is the recorded argv length of a handle delete, program name
// included: `nft delete rule ip aiboxd <chain> handle <N>` is eight words.
const nftRuleWords = 8

// cmd is one recorded invocation, aliased from the testkit recorder.
type cmd = testkit.Cmd

// provenUplink is the uplink every test pretends is the host's default route.
const provenUplink = testkit.ProvenUplink

// uplinkRoute is what `ip -4 route show default` prints on that host.
const uplinkRoute = testkit.UplinkRoute

// linkCarrier is a TAP that reports LOWER_UP, i.e. one a VMM holds.
var linkCarrier = testkit.LinkCarrier

// isProxyARPReadBack reports whether c is `ip netns exec <ns> sysctl -n <key>`,
// the observation half of the proxy_arp step.
func isProxyARPReadBack(c testkit.Cmd) bool {
	return c.Name == "ip" && hasPrefixArgs(c.Args, "netns", "exec") &&
		hasPrefixArgs(c.Args[3:], "sysctl", "-n")
}

// collidingIDs returns two NetworkIDs that naming.SubnetFor maps to the SAME
// /30.
//
// It is searched for rather than hardcoded so it cannot go stale: change the
// pool, the hash or the width and this keeps producing a real pair, and if the
// derivation ever stopped colliding at all it would fail loudly instead of the
// collision tests silently passing on a fixture that no longer collides.
//
// The search is bounded (a few hundred thousand ids against a 100k+ slot pool,
// which is the birthday regime) and is memoised for the whole test binary
// because it is a pure function of the derivation.
func collidingIDs(t *testing.T) (string, string) {
	t.Helper()
	if collisionFixture[0] != "" {
		return collisionFixture[0], collisionFixture[1]
	}
	seen := make(map[string]string, 1<<16)
	for i := 0; i < searchCollisionIDs; i++ {
		id := "collide-" + strconv.Itoa(i)
		s, err := naming.SubnetFor(id)
		if err != nil {
			t.Fatalf("naming.SubnetFor(%q): %v", id, err)
		}
		if other, ok := seen[s.GuestNet]; ok {
			collisionFixture = [2]string{other, id}
			return other, id
		}
		seen[s.GuestNet] = id
	}
	t.Fatalf("no two of %d NetworkIDs shared a /30; a 2^18-slot pool must collide "+
		"well inside that range, so the derivation no longer works the way the "+
		"collision tests assume", searchCollisionIDs)
	return "", ""
}

// searchCollisionIDs bounds the fixture search. Two ids from a 2^18-slot pool
// collide with probability over 50% after ~600 draws and above 99% by ~1300, so
// 8192 leaves a wide margin without making the suite slow.
const searchCollisionIDs = 8192

// collisionFixture memoises the pair found by collidingIDs.
var collisionFixture [2]string

// hasPrefixArgs reports whether args begins with prefix.
func hasPrefixArgs(args []string, prefix ...string) bool {
	return testkit.HasPrefixArgs(args, prefix...)
}

// findIndex returns the index of the first recorded line containing every one of
// want, or -1.
func findIndex(lines []string, want ...string) int {
	return testkit.FindIndex(lines, want...)
}

// listSays makes the runner answer the postrouting listing with one rule line and
// accept the handle delete that follows; see testkit.ListSays.
func listSays(rec *testkit.Runner, rule string) { testkit.ListSays(rec, rule) }

// ctx is a plain background context, named short because these tests take no
// cancellation.
func ctx() context.Context { return context.Background() }

// wantSubnetFor returns the addresses the naming slice derives for id, failing
// the test if it cannot. It is a helper only so each test reads as one
// expression.
func wantSubnetFor(t *testing.T, id string) naming.Subnet {
	t.Helper()
	s, err := naming.SubnetFor(id)
	if err != nil {
		t.Fatalf("naming.SubnetFor(%q): %v", id, err)
	}
	return s
}

// wantedGuestNetwork returns the network address the HOST ROUTE and every
// firewall match must carry, computed the kernel's way from the address that is
// on that segment.
//
// It is the network containing the GUEST's address (GuestIP), which is the
// segment every forwarded packet's source lives on. Deriving it from HostVethIP
// — the VETH segment — was the live defect: every assertion then compared the
// rule with the rule and never with the guest. See
// TestEgressMatchesTheGuestSegmentNotTheVethSegment for the test that derives
// from the attachment's own guest address; this helper is an expectation
// computed independently of Subnet.GuestNet (net.ParseCIDR on GuestIP, not a
// read of that field), so a bug in the derivation cannot hide behind itself.
func wantedGuestNetwork(t *testing.T, sandboxID string) string {
	t.Helper()
	s := wantSubnetFor(t, naming.NetnsName(sandboxID))
	return guestNetworkOf(t, s.GuestIP)
}

// guestNetworkOf is the network containing guestIP, at the one prefix length
// this topology proves.
func guestNetworkOf(t *testing.T, guestIP string) string {
	t.Helper()
	_, ipnet, err := net.ParseCIDR(guestIP + "/" + strconv.Itoa(naming.PrefixLen))
	if err != nil {
		t.Fatalf("guest address %q does not parse as a /%d: %v", guestIP, naming.PrefixLen, err)
	}
	return ipnet.String()
}

// vethNetworkOf is the OTHER /30, for the assertions that must prove the two
// are distinct and that the match is not on it.
func vethNetworkOf(t *testing.T, hostVethIP string) string {
	t.Helper()
	_, ipnet, err := net.ParseCIDR(hostVethIP + "/" + strconv.Itoa(naming.PrefixLen))
	if err != nil {
		t.Fatalf("host veth address %q does not parse as a /%d: %v", hostVethIP, naming.PrefixLen, err)
	}
	return ipnet.String()
}

// egressSliceAdapter builds an Egress whose firewall-tool lookup is pinned, so no
// test depends on what the machine running it has installed.
//
// tool selects the backend: iptablesBackend, nftBackend or noBackend for a host
// with neither.
func egressSliceAdapter(rec ports.Runner, tool backend) *egress.Egress {
	look := func(name string) (string, error) { return "/usr/sbin/" + name, nil }
	switch tool {
	case noBackend:
		look = func(string) (string, error) { return "", errors.New("not found") }
	case iptablesBackend:
		look = func(name string) (string, error) {
			if name == "iptables" || name == "sysctl" {
				return "/usr/sbin/" + name, nil
			}
			return "", errors.New("not found")
		}
	case bothBackends:
		look = func(name string) (string, error) { return "/usr/sbin/" + name, nil }
	case nftBackendOnly:
		look = func(name string) (string, error) {
			if name == "nft" || name == "sysctl" {
				return "/usr/sbin/" + name, nil
			}
			return "", errors.New("not found")
		}
	case noSysctl:
		look = func(name string) (string, error) {
			if name == "sysctl" {
				return "", errors.New("not found")
			}
			return "/usr/sbin/" + name, nil
		}
	}
	return &egress.Egress{Runner: rec, LookPath: look}
}

// backend selects which firewall tools the pinned lookup reports.
type backend int

const (
	// iptablesBackend is a host with iptables and sysctl but no nft: the default.
	iptablesBackend backend = iota
	// bothBackends is a host with both nft and iptables installed.
	bothBackends
	// nftBackendOnly is a host with nft and sysctl but no iptables.
	nftBackendOnly
	// noBackend is a host with no firewall tool at all.
	noBackend
	// noSysctl is a host with iptables but no sysctl.
	noSysctl
)

// iptablesTool is the iptables FirewallTool, named here so a test does not have
// to reach into the firewall package for the common case.
func iptablesTool() ports.FirewallTool { return firewall.IPTables() }

// attachment builds the attachment a sandbox's Attach would have returned: the
// derived namespace name, the derived TAP, and the derived guest address.
func attachment(t *testing.T, sandboxID string) model.Attachment {
	t.Helper()
	ns := naming.NetnsName(sandboxID)
	subnet := wantSubnetFor(t, ns)
	att, err := model.NewAttachment(model.AttachmentSpec{
		NetworkID: ns,
		TAP:       naming.TapName(sandboxID),
		IP:        subnet.GuestIP,
		PrefixLen: naming.PrefixLen,
		MAC:       naming.MACForSandbox(sandboxID),
	})
	if err != nil {
		t.Fatalf("model.NewAttachment(%q): %v", sandboxID, err)
	}
	return att
}

// egressAttachOK is attachment for the fixture sandbox id the tests use, named
// after the helper the root adapter's suite calls so the two read alike.
func egressAttachOK(t *testing.T) model.Attachment {
	t.Helper()
	return attachment(t, "sb-1")
}

// egressRecording builds an attachment, teaches the recorder the answers a real
// host gives, and runs the egress step. It returns the egress attachment and the
// recorder index marking the FIRST command egress emitted, so assertions are not
// confused by the attachment's own setup.
//
// The two answers a REAL host gives that the plain default would get wrong:
//
//   - `iptables -C FORWARD ...` exits NON-ZERO for a rule that is not there
//     (testkit.FilterTable models it from the inserts the same recording made).
//   - the proxy_arp read-back returns the value the write just set, because
//     Egress VERIFIES that write by reading it back.
func egressRecording(t *testing.T, rec *testkit.Runner, tool backend) (model.Attachment, int) {
	t.Helper()
	att := egressAttachOK(t)
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	start := len(rec.Lines())
	egress, err := egressSliceAdapter(rec, tool).Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}
	return egress, start
}

// attWithPeer returns att with the host peer recorded, which is the shape a
// Detach is handed for a sandbox that got egress.
func attWithPeer(t *testing.T, att model.Attachment, veth, ip string) model.Attachment {
	t.Helper()
	with, err := att.WithHostPeer(veth, ip)
	if err != nil {
		t.Fatalf("WithHostPeer(%q, %q): %v", veth, ip, err)
	}
	return with
}

// callAt returns the recorded command at index i of lines (egress-relative).
func callAt(t *testing.T, rec *testkit.Runner, start, i int) testkit.Cmd {
	t.Helper()
	calls := rec.Calls()
	if start+i < 0 || start+i >= len(calls) {
		t.Fatalf("no recorded command at egress index %d (recorded %d)", i, len(calls)-start)
	}
	return calls[start+i]
}

// findExact returns the index of the first recorded command equal to argv element
// for element, or -1.
//
// Exact equality, not findIndex's substring form, because the single-argument
// difference several tests look for is `-I` versus `-A`: "-I FORWARD 1" contains
// neither "-A FORWARD 1" nor the reverse, but the subnet argument also matches a
// MASQUERADE rule's -s prefix, so a substring match could be satisfied by the
// wrong command entirely.
func findExact(calls []testkit.Cmd, name string, argv []string) int {
	for i, c := range calls {
		if c.Name != name || len(c.Args) != len(argv) {
			continue
		}
		same := true
		for j := range argv {
			if c.Args[j] != argv[j] {
				same = false
				break
			}
		}
		if same {
			return i
		}
	}
	return -1
}

// wantNetnsForwardWrite is the exact argv Egress must emit to enable forwarding
// inside the sandbox namespace: `ip netns exec <ns> sysctl -w
// net.ipv4.ip_forward=1`.
//
// Recorder args exclude the program name, so the fixture is the argument list
// only, matching hasPrefixArgs' shape everywhere else in this package. It is a
// helper rather than an inline literal so all the assertions agree on ONE
// spelling; a test that compared against a copy of the literal it is testing
// could not fail when the literal is wrong.
func wantNetnsForwardWrite(ns string) []string {
	return []string{"netns", "exec", ns, "sysctl", "-w", "net.ipv4.ip_forward=1"}
}

// wantProxyARPWrite is the exact argv Egress must emit to make the namespace
// answer ARP on behalf of the guest: `ip netns exec <ns> sysctl -w
// net.ipv4.conf.<iface>.proxy_arp=1`.
//
// ns and iface are passed in because BOTH must be derived from the sandbox's own
// identity; a helper taking the sandbox id and deriving them the test's way would
// agree with the production helper by construction.
func wantProxyARPWrite(ns, iface string) []string {
	return []string{"netns", "exec", ns, "sysctl", "-w",
		"net.ipv4.conf." + iface + ".proxy_arp=1"}
}

// wantProxyARPReadBack is the exact argv that OBSERVES the setting:
// `ip netns exec <ns> sysctl -n net.ipv4.conf.<iface>.proxy_arp`.
//
// `-n` and not `-w`: this is the read half. It deliberately repeats the key
// rather than building it from the write's argv, so a key spelled differently in
// the two places is caught rather than hidden.
func wantProxyARPReadBack(ns, iface string) []string {
	return []string{"netns", "exec", ns, "sysctl", "-n",
		"net.ipv4.conf." + iface + ".proxy_arp"}
}

// wantForwardAccept returns the two argv Egress must emit to let the sandbox's
// packets traverse the host's FORWARD chain, keyed by direction.
//
// The subnet is taken from wantedGuestNetwork, which recomputes the network from
// the derived guest address, so a test can never agree with a literal the code
// also wrote.
func wantForwardAccept(t *testing.T, sandboxID string) (src, dst []string) {
	t.Helper()
	subnet := wantedGuestNetwork(t, sandboxID)
	return []string{"-w", "-I", "FORWARD", "1", "-s", subnet, "-j", "ACCEPT"},
		[]string{"-w", "-I", "FORWARD", "1", "-d", subnet, "-j", "ACCEPT"}
}

// wantForwardDrop returns the two argv Detach must emit to remove them.
func wantForwardDrop(t *testing.T, sandboxID string) (src, dst []string) {
	t.Helper()
	subnet := wantedGuestNetwork(t, sandboxID)
	return []string{"-w", "-D", "FORWARD", "-s", subnet, "-j", "ACCEPT"},
		[]string{"-w", "-D", "FORWARD", "-d", subnet, "-j", "ACCEPT"}
}
