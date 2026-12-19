package network

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// LIMITATION AND THE DEFECT CLASS THIS FILE EXISTS FOR, together, because the
// first is why the second went unnoticed for four rounds of green tests.
//
// Every assertion in this file — and every assertion in egress_test.go,
// egress_route_test.go and egress_forward_test.go — is on the ARGV Egress and
// Detach emit, through the recorder seam. They prove the commands were ISSUED,
// in an order that can work. They do not prove a packet flows.
//
// That distinction is not academic here. Each earlier round asserted its argv,
// went green, and shipped a sandbox that still dropped every packet: first the
// netns had no address, then no default route, then no ip_forward inside the
// namespace, and now the HOST's FORWARD chain. Measured on the live host, the
// FORWARD chain had `policy DROP` and had dropped 63 packets, while the
// sandbox's MASQUERADE rule showed `pkts 0` — nothing ever reached POSTROUTING
// to be NATed. No argv test in this package could see that: the policy is an
// attribute of the host's firewall, set by Docker before aiboxd ran, and the
// recorder has no filter table.
//
// So a green run here means "the commands were issued", and NOTHING MORE. The
// DATA PATH requires a live boot with a real privileged host, a real guest, and
// a real `wget` or `curl` from inside the guest; until that is run, egress is
// unverified.

// wantForwardAccept returns the two argv Egress must emit to let the sandbox's
// packets traverse the host's FORWARD chain, keyed by direction.
//
// The subnet is taken from the CALLER (wantedGuestNetwork, which recomputes the
// network from the derived guest address rather than reading the field the code
// wrote), so a test can never agree with a literal the code also wrote.
// Recorder args exclude the program name, so the fixture is the argument list
// only, matching hasPrefixArgs.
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

// findExact returns the index of the first recorded command equal to argv
// element for element, or -1.
//
// Exact equality, not findIndex's substring form, because the single-argument
// difference this tests for is `-I` versus `-A`: "-I FORWARD 1" contains neither
// "-A FORWARD 1" nor the reverse, but the subnet argument also matches a
// MASQUERADE rule's -s prefix, so a substring match could be satisfied by the
// wrong command entirely.
func findExact(calls []cmd, name string, argv []string) int {
	for i, c := range calls {
		if c.name != name || len(c.args) != len(argv) {
			continue
		}
		same := true
		for j := range argv {
			if c.args[j] != argv[j] {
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

// TestEgressAcceptsForwardedSandboxTraffic pins the step that made every prior
// round of egress work inert: traversing the host's FORWARD chain.
//
// A sandbox packet leaves the guest, crosses the TAP, is forwarded by the
// namespace to the veth, and arrives at the HOST to be forwarded from the veth
// to the uplink. That last hop is the FORWARD chain, and Docker installs it with
// `policy DROP` plus its own DOCKER-USER/DOCKER-FORWARD chains. With no ACCEPT
// for the sandbox's subnet the packet is dropped there, POSTROUTING is never
// reached, and the MASQUERADE rule's counter stays at 0 while every address,
// route and forwarding flag is correct — which is exactly what was measured.
//
// BOTH directions are asserted because they are two different packets: the
// outbound one is matched by -s (it comes FROM the sandbox), the reply is
// matched by -d (it goes TO the sandbox). An -s-only rule lets the request out
// and drops every answer, which looks like a broken uplink.
//
// Mutation checks that redden this:
//   - dropping the -d (reply) rule, leaving only the outbound one, so replies
//     are dropped and the guest's request times out;
//   - dropping the -s rule instead, so the request is dropped first;
//   - changing -I to -A (see TestEgressForwardAcceptsAreInsertedAtTheTop, which
//     is where that mutation belongs, but this test also fails because the argv
//     is compared element for element);
//   - scoping either rule to a literal instead of the computed subnet.
func TestEgressAcceptsForwardedSandboxTraffic(t *testing.T) {
	rec := &recorder{}
	att, start := egressRecording(t, rec, iptables{})
	calls := rec.calls()[start:]
	vh := vethHostName(att.NetworkID)

	src, dst := wantForwardAccept(t, "sb-1")
	iSrc := findExact(calls, "iptables", src)
	iDst := findExact(calls, "iptables", dst)
	if iSrc < 0 {
		t.Errorf("Egress never emitted `iptables %s`; the host's FORWARD chain has policy DROP "+
			"(Docker installs it), so the sandbox's outbound packet is dropped before POSTROUTING "+
			"and the masquerade rule never matches. Emitted:\n  %s",
			strings.Join(src, " "), strings.Join(rec.lines()[start:], "\n  "))
	}
	if iDst < 0 {
		t.Errorf("Egress never emitted `iptables %s`; without it the REPLY to the sandbox is "+
			"dropped by the same FORWARD policy, so the guest's request goes out and nothing "+
			"comes back. Emitted:\n  %s",
			strings.Join(dst, " "), strings.Join(rec.lines()[start:], "\n  "))
	}
	if t.Failed() {
		return
	}

	// The veth must already exist: ACCEPTing traffic for a subnet the host has
	// no device for forwards nothing, and the rules are part of wiring the
	// sandbox, not of the host's static policy.
	iVeth := findIndex(rec.lines()[start:], "ip link add "+vh)
	if !(iVeth >= 0 && iVeth < iSrc && iVeth < iDst) {
		t.Errorf("the FORWARD ACCEPTs (src index %d, dst index %d) came at/before the veth "+
			"creation (index %d); the device the traffic arrives on must exist first",
			iSrc, iDst, iVeth)
	}

	// The rules must name the COMPUTED subnet, never the guest's own address
	// with a /30 — the spelling the route test already exists to forbid.
	subnet := wantedGuestNetwork(t, "sb-1")
	guestAddr := wantSubnetFor(t, att.NetworkID).GuestIP + "/" + itoa(prefixLen)
	for _, i := range []int{iSrc, iDst} {
		if joined := strings.Join(calls[i].args, " "); strings.Contains(joined, guestAddr) {
			t.Errorf("FORWARD rule %q carries the guest-address spelling %q; the match must be "+
				"the network address %q", calls[i].line(), guestAddr, subnet)
		}
	}
}

// TestEgressForwardAcceptsAreInsertedAtTheTop pins -I ... 1 and forbids -A.
//
// THIS IS THE SUBTLEST PART OF THE FIX. The FORWARD chain already contains
// Docker's DOCKER-USER and DOCKER-FORWARD jumps, and those chains end in DROP.
// `-A FORWARD` appends AFTER them, so the ACCEPT is never reached and the rule
// is inert — indistinguishable from not having written it, except that `iptables
// -L FORWARD` shows a rule that looks right. `-I FORWARD 1` inserts at position
// 1, ahead of Docker's chains, which is the only placement where the ACCEPT is
// evaluated before the DROP.
//
// The position argument is asserted, not merely the -I flag: `-I FORWARD` with
// no position would also be evaluated too late in some chains, and the fix is
// specifically position 1.
//
// Mutation checks that redden this:
//   - changing -I to -A (the defect: the rule is appended after Docker's DROP);
//   - keeping -I but dropping the position argument;
//   - inserting at any other position, e.g. 2.
func TestEgressForwardAcceptsAreInsertedAtTheTop(t *testing.T) {
	rec := &recorder{}
	_, start := egressRecording(t, rec, iptables{})
	calls := rec.calls()[start:]
	lines := rec.lines()[start:]
	subnet := wantedGuestNetwork(t, "sb-1")

	src, dst := wantForwardAccept(t, "sb-1")
	for _, want := range [][]string{src, dst} {
		if findExact(calls, "iptables", want) >= 0 {
			continue
		}
		// Not present in the required form: say which wrong form was emitted,
		// so a regression reads as "-A instead of -I 1" rather than "missing".
		if i := findIndex(lines, "-A FORWARD"); i >= 0 {
			t.Errorf("Egress appended to FORWARD: %q. Docker's DOCKER-USER and DOCKER-FORWARD "+
				"chains sit at the top of FORWARD and end in DROP, so an appended ACCEPT is "+
				"never reached. It must be `-I FORWARD 1` (insert at the top): %q",
				lines[i], strings.Join(want, " "))
			continue
		}
		if i := findIndex(lines, "-I FORWARD"); i >= 0 {
			t.Errorf("Egress inserted into FORWARD but not at position 1: %q; want %q",
				lines[i], strings.Join(want, " "))
			continue
		}
		t.Errorf("Egress emitted no FORWARD ACCEPT for %s; want `iptables %s`",
			subnet, strings.Join(want, " "))
	}

	// No `-A FORWARD` in any form: the append form is the defect itself, so it
	// is rejected outright rather than merely being insufficient.
	for _, l := range lines {
		if strings.Contains(l, "-A FORWARD") {
			t.Errorf("Egress emitted an APPEND to FORWARD: %q; only `-I FORWARD 1` is evaluated "+
				"before Docker's chains", l)
		}
	}
}

// TestEgressForwardAcceptsPrecedeTheMasqueradeRule pins the order against the
// NAT rule.
//
// A FORWARD ACCEPT written after the MASQUERADE append is not proven broken at
// that instant — the two chains are consulted in a fixed order regardless of the
// order the rules were written — but it is the wrong sequence for a reason that
// bites in practice: if the MASQUERADE append succeeds and the FORWARD insert
// then fails, the sandbox is left with a NAT rule whose packets the filter table
// drops, and the setup fails on a host that now needs manual cleanup. Writing the
// filter rule first means a failure there leaves no rule behind at all.
//
// It also makes the argv sequence readable as the dependency order the data path
// has: the packet must be allowed to be forwarded before there is any point
// NATing it.
//
// Mutation checks that redden this:
//   - moving the two FORWARD inserts after the MASQUERADE append;
//   - moving the MASQUERADE append before them.
func TestEgressForwardAcceptsPrecedeTheMasqueradeRule(t *testing.T) {
	rec := &recorder{}
	_, start := egressRecording(t, rec, iptables{})
	calls := rec.calls()[start:]
	lines := rec.lines()[start:]

	src, dst := wantForwardAccept(t, "sb-1")
	iSrc := findExact(calls, "iptables", src)
	iDst := findExact(calls, "iptables", dst)
	iRule := findIndex(lines, "-A POSTROUTING", wantedGuestNetwork(t, "sb-1"))
	if iSrc < 0 || iDst < 0 {
		t.Fatalf("the FORWARD ACCEPTs were not emitted at all (src=%d dst=%d); this test exists "+
			"for their ORDER. Emitted:\n  %s", iSrc, iDst, strings.Join(lines, "\n  "))
	}
	if iRule < 0 {
		t.Fatalf("no masquerade rule was emitted; emitted:\n  %s", strings.Join(lines, "\n  "))
	}

	if !(iSrc < iRule) {
		t.Errorf("the outbound FORWARD ACCEPT (index %d) came after the masquerade rule (index "+
			"%d); the packet has to be allowed through the filter table before NAT can apply to it",
			iSrc, iRule)
	}
	if !(iDst < iRule) {
		t.Errorf("the reply FORWARD ACCEPT (index %d) came after the masquerade rule (index %d)",
			iDst, iRule)
	}
}

// TestEgressNftAlsoAcceptsForwardedTraffic pins the NFT BACKEND.
//
// The nft implementation must be the same fix in the same shape as its
// MASQUERADE rule, which lives in its own `ip aiboxd` table with a
// hook-style chain (`type nat hook postrouting`), not in a shared table. The
// filter half therefore gets `ip aiboxd` too, with a
// `type filter hook forward` chain, and the identical two matches: `ip saddr`
// for the outbound packet and `ip daddr` for the reply.
//
// It is a separate test because the two backends emit different binaries and a
// change that only fixes iptables would otherwise pass every test above while an
// nft-only host dropped exactly the same packets.
//
// Mutation checks that redden this:
//   - implementing the filter rule only for iptables (the nft host is then
//     exactly as broken as before);
//   - omitting the `ip daddr` (reply) rule, as in the iptables mutation;
//   - putting the filter rule in a differently shaped structure than the NAT
//     rule, e.g. a bare `nft add rule ip filter forward` chain in another table,
//     so the chain type/priority is untested;
//   - scoping the rules to a literal instead of the computed subnet.
func TestEgressNftAlsoAcceptsForwardedTraffic(t *testing.T) {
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
		t.Fatalf("Egress on an nft-only host: %v", err)
	}
	calls := rec.calls()[before:]
	lines := rec.lines()[before:]
	subnet := wantedGuestNetwork(t, "sb-1")

	// The chain carrying the filter rules must be declared with the forward
	// hook, mirroring how the NAT rule's chain is declared.
	iFilterChain := findIndex(lines, "add chain ip aiboxd forward")
	if iFilterChain < 0 {
		t.Errorf("the nft backend declared no forward chain in the aiboxd table; emitted:\n  %s",
			strings.Join(lines, "\n  "))
	} else {
		chain := strings.Join(calls[iFilterChain].args, " ")
		for _, want := range []string{"type", "filter", "hook", "forward"} {
			if !strings.Contains(chain, want) {
				t.Errorf("nft forward chain = %q, want it declared as %q like the NAT chain is",
					chain, "type filter hook forward")
			}
		}
	}

	for _, dir := range []string{"saddr", "daddr"} {
		want := []string{"add", "rule", "ip", "aiboxd", "forward",
			"ip", dir, subnet, "accept"}
		if findExact(calls, "nft", want) < 0 {
			t.Errorf("the nft backend emitted no `nft %s`; an nft-only host drops the sandbox's "+
				"forwarded packet exactly as an iptables host does. Emitted:\n  %s",
				strings.Join(want, " "), strings.Join(lines, "\n  "))
		}
	}

	// And it must not have fallen back to iptables.
	for _, l := range lines {
		if strings.Contains(l, "iptables") {
			t.Errorf("the nft backend emitted an iptables command: %q", l)
		}
	}
}

// TestDetachRemovesTheForwardAccepts pins the TEARDOWN and its position.
//
// A leaked ACCEPT for 10.0.0.0/30 is a widening of the host's firewall for a
// subnet no sandbox is using — small, because every sandbox uses the same
// subnet and uses it only while live, but real: it is a rule that says "forward
// anything from/to 10.0.0.0/30" with no owner left to justify it. Both rules
// must be deleted, and each with the SAME match it was added with: `-D` with a
// mismatched subnet or direction finds nothing and leaks the other one.
//
// They go in detachRule, alongside the masquerade delete and therefore BEFORE
// `ip netns del` and before the host route is deleted. Two reasons: they are
// root-namespace objects that would otherwise outlive the namespace, and the
// host route deletion is the last thing that needs the veth's name.
//
// Mutation checks that redden this:
//   - removing both deletes from teardown (the leak);
//   - removing only one of the two;
//   - deleting them after the host route (`ip route del`), which is the
//     positional assert below;
//   - deleting with a -s only, so the -d rule leaks;
//   - deleting a different subnet than was added.
func TestDetachRemovesTheForwardAccepts(t *testing.T) {
	rec := &recorder{}
	att := attachOK(t, rec)
	egressUplinkTo(rec)
	proxyARPAnswers(rec, "1")
	n := egressAdapter(t, rec, iptables{})
	att, err := n.Egress(context.Background(), att)
	if err != nil {
		t.Fatalf("Egress: %v", err)
	}
	vh := vethHostName(att.NetworkID)
	before := len(rec.lines())

	if err := n.Detach(context.Background(), att); err != nil {
		t.Fatalf("Detach: %v", err)
	}
	calls := rec.calls()[before:]
	lines := rec.lines()[before:]

	srcDrop, dstDrop := wantForwardDrop(t, "sb-1")
	iSrc := findExact(calls, "iptables", srcDrop)
	iDst := findExact(calls, "iptables", dstDrop)
	if iSrc < 0 {
		t.Errorf("Detach never emitted `iptables %s`; the outbound ACCEPT leaks past the sandbox "+
			"and keeps 10.0.0.0/30 forwardable on the host forever. Emitted:\n  %s",
			strings.Join(srcDrop, " "), strings.Join(lines, "\n  "))
	}
	if iDst < 0 {
		t.Errorf("Detach never emitted `iptables %s`; the reply ACCEPT leaks the same way. "+
			"Emitted:\n  %s", strings.Join(dstDrop, " "), strings.Join(lines, "\n  "))
	}
	if t.Failed() {
		return
	}

	// Both deletes happen in detachRule, so before the netns, the host route
	// and the veth — the host route in particular is the step the brief names.
	iRoute := findIndex(lines, "ip route del "+wantedGuestNetwork(t, "sb-1")+" dev "+vh)
	iNS := findIndex(lines, "ip netns del "+att.NetworkID)
	iVeth := findIndex(lines, "ip link del "+vh)
	if iRoute < 0 || iNS < 0 || iVeth < 0 {
		t.Fatalf("Detach did not emit the route (%d), netns (%d) or veth (%d) delete; this test "+
			"exists for the order of the FORWARD deletes against them. Emitted:\n  %s",
			iRoute, iNS, iVeth, strings.Join(lines, "\n  "))
	}
	for name, i := range map[string]int{"host route delete": iRoute, "netns delete": iNS, "veth delete": iVeth} {
		if !(iSrc < i) || !(iDst < i) {
			t.Errorf("a FORWARD ACCEPT delete (src %d, dst %d) came at/after the %s (index %d); "+
				"the rules are root-namespace objects and must go first, in detachRule",
				iSrc, iDst, name, i)
		}
	}
}

// TestEgressUnwindsTheForwardAcceptsOnFailure pins the MID-SETUP unwind.
//
// The insert is the LAST iptables step, so the only failure that can follow it
// inside Egress is the masquerade append — which is also the one most likely to
// fail (a missing nat table, no permission). When it does, the two ACCEPTs are
// already in the host's FORWARD chain and the attachment the app holds from
// Egress is never persisted, so Detach will never be handed anything that finds
// them.
// They must be unwound by Egress itself, alongside the route and the veth.
//
// Mutation checks that redden this:
//   - appending the two undos only after the masquerade append succeeds;
//   - forgetting the FORWARD rules in the unwind altogether;
//   - unwinding them AFTER `ip link del vh-*` instead of before it.
func TestEgressUnwindsTheForwardAcceptsOnFailure(t *testing.T) {
	rec := &recorder{}
	att := attachOK(t, rec)
	before := len(rec.lines())
	vh := vethHostName(att.NetworkID)

	n := egressAdapter(t, rec, iptables{})
	egressFilterTable(rec)
	inner := rec.respond
	rec.respond = func(c cmd, i int) ([]byte, error) {
		if out, err := inner(c, i); !errors.Is(err, errNoOpinion) {
			return out, err
		}
		if strings.Contains(c.line(), "-A POSTROUTING") {
			return nil, errors.New("iptables: Permission denied")
		}
		if c.name == "ip" && hasPrefixArgs(c.args, "-4", "route", "show", "default") {
			return []byte(uplinkRoute + "\n"), nil
		}
		return nil, errNoOpinion
	}
	if _, err := n.Egress(context.Background(), att); err == nil {
		t.Fatal("Egress returned nil after the masquerade rule failed")
	}
	calls := rec.calls()[before:]
	lines := rec.lines()[before:]

	iAdd, _ := wantForwardAccept(t, "sb-1")
	srcDrop, dstDrop := wantForwardDrop(t, "sb-1")
	iSrcAdd := findExact(calls, "iptables", iAdd)
	iSrcDel := findExact(calls, "iptables", srcDrop)
	iDstDel := findExact(calls, "iptables", dstDrop)
	if iSrcAdd < 0 {
		t.Fatalf("Egress never inserted the outbound FORWARD ACCEPT, so this test cannot see the "+
			"unwind:\n  %s", strings.Join(lines, "\n  "))
	}
	if iSrcDel < 0 {
		t.Errorf("a failed Egress left the outbound FORWARD ACCEPT in place; emitted after the "+
			"failure:\n  %s", strings.Join(lines, "\n  "))
	}
	if iDstDel < 0 {
		t.Errorf("a failed Egress left the reply FORWARD ACCEPT in place; emitted after the "+
			"failure:\n  %s", strings.Join(lines, "\n  "))
	}
	if t.Failed() {
		return
	}
	if !(iSrcAdd < iSrcDel) {
		t.Errorf("the FORWARD delete (index %d) came before the insert (index %d)", iSrcDel, iSrcAdd)
	}
	if iVeth := findIndex(lines, "ip link del "+vh); iVeth >= 0 && !(iSrcDel < iVeth && iDstDel < iVeth) {
		t.Errorf("a FORWARD ACCEPT delete (src %d, dst %d) came after the veth delete (index %d); "+
			"the reverse-order unwind must take the rules before the device", iSrcDel, iDstDel, iVeth)
	}
}

// TestEgressDoesNotStackDuplicateForwardAccepts pins IDEMPOTENCY.
//
// A duplicated Egress (a retry, or a create compensated and re-driven) must not
// leave two copies of each ACCEPT in the host's FORWARD chain. `iptables -A`
// would; insert does too. The mechanism is `iptables -C` (check) before
// `-I`, in the same spirit as isRouteExists for the host route: the desired end
// state is "exactly one rule", so the rule is tested for presence first and only
// inserted when absent.
//
// This test drives Egress twice with a recorder that ANSWERS the check as a real
// host would: -C succeeds only once a matching rule has been inserted. The
// second run must then emit no insert at all.
//
// Mutation checks that redden this:
//   - inserting without checking first (two ACCEPTs after two Egress calls);
//   - checking with -C but ignoring its result and inserting anyway;
//   - checking for a different match than is inserted, so the check never
//     matches and every call inserts.
func TestEgressDoesNotStackDuplicateForwardAccepts(t *testing.T) {
	rec := &recorder{}
	att := attachOK(t, rec)
	egressUplinkTo(rec)
	n := egressAdapter(t, rec, iptables{})

	// Model the filter table: a rule is "present" once an -I for the same
	// direction has been emitted and is still present. The direction+subnet
	// pair is found by scanning, because -C and -I put it at different offsets.
	present := map[string]bool{}
	specKey := func(args []string) string {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-s" || args[i] == "-d" {
				return args[i] + " " + args[i+1]
			}
		}
		return ""
	}
	rec.respond = func(c cmd, _ int) ([]byte, error) {
		if isProxyARPReadBack(c) {
			return []byte("1\n"), nil
		}
		if c.name == "ip" && hasPrefixArgs(c.args, "-4", "route", "show", "default") {
			return []byte(uplinkRoute + "\n"), nil
		}
		if c.name != "iptables" {
			return nil, errNoOpinion
		}
		if hasPrefixArgs(c.args, "-w", "-C", "FORWARD") {
			if present[specKey(c.args)] {
				return nil, nil
			}
			return nil, errors.New("iptables: Bad rule (does a matching rule exist in that chain?)")
		}
		if hasPrefixArgs(c.args, "-w", "-I", "FORWARD", "1") {
			present[specKey(c.args)] = true
		}
		return nil, errNoOpinion
	}

	first := len(rec.lines())
	if _, err := n.Egress(context.Background(), att); err != nil {
		t.Fatalf("first Egress: %v", err)
	}
	second := len(rec.lines())
	if _, err := n.Egress(context.Background(), att); err != nil {
		t.Fatalf("second Egress: %v", err)
	}

	src, dst := wantForwardAccept(t, "sb-1")
	inserts := 0
	for _, c := range rec.calls()[second:] {
		if c.name != "iptables" {
			continue
		}
		if findExact([]cmd{c}, "iptables", src) >= 0 || findExact([]cmd{c}, "iptables", dst) >= 0 {
			inserts++
			t.Errorf("the second Egress inserted the FORWARD ACCEPT again: %q; two ACCEPTs for "+
				"the same subnet are one leaked rule per duplicate call", c.line())
		}
	}
	if inserts == 0 {
		// Prove the test can see an insert at all: the FIRST call must have
		// produced two, or the model above is not exercising anything.
		firstInserts := 0
		for _, c := range rec.calls()[first:second] {
			if c.name == "iptables" &&
				(findExact([]cmd{c}, "iptables", src) >= 0 || findExact([]cmd{c}, "iptables", dst) >= 0) {
				firstInserts++
			}
		}
		if firstInserts != 2 {
			t.Fatalf("the first Egress inserted %d FORWARD ACCEPTs, want 2; this test cannot "+
				"observe the idempotency it asserts. Emitted:\n  %s", firstInserts,
				strings.Join(rec.lines()[first:second], "\n  "))
		}
	}
}
