package network

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	"aiboxd/internal/ports"
)

// Egress topology, per sandbox. TWO /30s, and the distinction is the whole
// point of this comment — an earlier version of this file matched the wrong one
// and every guest packet was dropped.
//
//	GUEST segment  = GuestIP & /30      → the guest, and the TAP's gateway
//	  the TAP (tap-*) is addressed HostIP/30 INSIDE the netns; the guest is
//	  GuestIP/30 on it. Example: HostIP .9, GuestIP .10 → 10.75.239.8/30.
//	  This is the segment whose source address appears in every forwarded
//	  packet, so it is what MASQUERADE and both FORWARD ACCEPTs must match,
//	  and it is what the HOST ROUTE must route back to the veth.
//
//	VETH segment   = HostVethIP & /30   → the two veth ends only
//	  NetnsVethIP/30 inside the namespace, HostVethIP/30 in the host. Example:
//	  .13 and .14 → 10.75.239.12/30. Nothing is ever forwarded FROM here: it
//	  is a point-to-point link between the namespace and the host, and its
//	  addresses belong to the host and to the namespace, not to a guest.
//
// There are NO address constants here. subnetFor (network.go) derives both
// /30s from the sandbox's NetworkID; every consumer in this file reads them
// from the one sandboxSubnet value Egress resolves at the top, so there is
// exactly one spelling of each address on this path.
//
// guestRoutePrefix is that choke point's name: the HOST ROUTE destination and
// every firewall match (MASQUERADE, and both FORWARD ACCEPTs) are built from it,
// so they cannot name different networks. It computed the network from the VETH
// end, which is why a live sandbox with guest 10.75.239.10 got rules against
// 10.75.239.12/30 (.12-.15) and the guest's traffic matched none of them; and
// it once computed from a package constant, which was correct for one sandbox
// and wrong for two.
//
// It is derived from GuestIP, through net.ParseCIDR, so the guest's own address
// is inside the answer by construction rather than by agreement.
func guestRoutePrefix(s sandboxSubnet) string {
	_, ipnet, err := net.ParseCIDR(s.GuestIP + "/" + itoa(prefixLen))
	if err != nil {
		// subnetFor builds GuestIP from four bytes, so it always parses; a
		// failure here means the field was overwritten, and returning an empty
		// match would install a rule that matches nothing (or everything).
		return ""
	}
	return ipnet.String()
}

// vethPrefix is the veth pair's prefix length. It is the same /30 shape as the
// TAP's, on its own two addresses.
const vethPrefix = prefixLen

// procSysForward is the sysctl file, written directly rather than through
// `sysctl -w`: it is the kernel's interface, it exists on every host that can
// run a netns, and a missing `sysctl` binary would otherwise look like a
// successful enable.
//
// The same write INSIDE a namespace deliberately does not use this path. See
// enableNetnsForwarding.
const procSysForward = "/proc/sys/net/ipv4/ip_forward"

// netnsForwardKey is the namespace-scoped forwarding sysctl, spelled the way
// `sysctl` accepts it: dotted, no /proc/sys prefix.
const netnsForwardKey = "net.ipv4.ip_forward=1"

// enableNetnsForwarding turns on IPv4 forwarding inside the sandbox namespace.
//
// net.ipv4.ip_forward is PER NETWORK NAMESPACE. The host-wide write that
// follows only enables the host's own hop, from the veth to the uplink. A packet
// arriving on the sandbox's TAP is addressed to 1.1.1.1, not to the namespace,
// so the NAMESPACE has to forward it to the veth — and a fresh namespace starts
// at the kernel default 0, whatever the host says. Without this the namespace
// drops the packet before POSTROUTING, which is why the masquerade rule's
// counter stays 0 while the routing table is completely correct.
//
// WHY `sysctl -w` AND NOT `echo 1 > /proc/sys/net/ipv4/ip_forward`: writing
// through /proc would work — resolution follows the CALLING TASK's netns, not
// the mount (net_ctl_header_lookup() returns current->nsproxy->net_ns->sysctls,
// and iproute2's netns_switch() remounts /sys only, never /proc) — but nothing
// in that argv says which namespace it targets: the identical command outside
// `ip netns exec` sets the host, so a dropped wrapper would look like a fix and
// be a no-op. `sysctl`'s own contract is "operate on the current network
// namespace", which is what makes the argv self-describing.
//
// The sysctl binary is located in Egress before anything is touched (see
// firewallTool), for the same reason the firewall tool is: a missing binary must
// be a typed failure, not a silently skipped enable.
//
// UNDO: none, and deliberately not for symmetry's sake. The value lives in the
// namespace, so `ip netns del` takes it with the addresses and routes; running
// a command inside a namespace that is about to cease to exist would be the
// worse choice.
func (n *Network) enableNetnsForwarding(ctx context.Context, netns string) error {
	if _, err := n.run(ctx, []string{"ip", "netns", "exec", netns, "sysctl", "-w", netnsForwardKey}); err != nil {
		return fmt.Errorf("%w: enable IPv4 forwarding inside namespace %s: %w", ErrEgress, netns, err)
	}
	return nil
}

// vethHostName is the host end of the pair.
func vethHostName(netns string) string { return fitName("vh-", netns) }

// vethGuestName is the end that stays inside the netns.
func vethGuestName(netns string) string { return fitName("vg-", netns) }

// proxyARPKey is the interface-scoped ARP-proxy sysctl for the namespace's veth
// end, spelled the way `sysctl` accepts it: dotted, no /proc/sys prefix.
//
// proxy_arp_pvlan, arp_ignore and arp_announce are deliberately absent: only
// proxy_arp=1 was measured against the live sandbox, and an unmeasured sysctl is
// a change nobody can attribute to a packet.
func proxyARPKey(vg string) string {
	return "net.ipv4.conf." + vg + ".proxy_arp=1"
}

// proxyARPReadKey is the same setting WITHOUT the assignment, for the `-n`
// read-back. It is built from the same vg, so the write and the read cannot
// name different interfaces.
func proxyARPReadKey(vg string) string {
	return "net.ipv4.conf." + vg + ".proxy_arp"
}

// enableProxyARP makes the sandbox namespace answer ARP on behalf of the guest.
//
// WHY IT IS NEEDED AT ALL, measured: ARP DOES NOT TRAVERSE ROUTERS, and this
// topology has three hops — host → vh-* → vg-* (inside the namespace) → tap-* →
// guest. The host routes the guest's /30 to vh-* and then ARPs for the guest's
// address on it; that broadcast crosses the veth to vg-*, which is addressed on
// the OTHER /30 and does not own the guest's address, so nothing answers. The
// host's neighbour entry reads
//
//	10.118.70.210 dev vh-netns-sb-2  FAILED
//
// and no reply can be addressed, however correct the addresses, routes, rules
// and counters are — and they were: netns ForwDatagrams 51, OutTransmits 53,
// vh-* RX 66, MASQUERADE matching, FORWARD ACCEPTing, and the guest still lost
// every packet. ARP is not forwarded, not matched by FORWARD, and not counted by
// any of them, which is why this was invisible to both the counters and the argv
// tests. With this sysctl the namespace answers with its own MAC — the right
// MAC, because the packet is then forwarded inside the namespace to the TAP —
// and the host reads `lladdr 8e:6c:29:28:81:9d REACHABLE`.
//
// ONLY vg-*, and only the namespace's end needs it: vg-* is the interface the
// host's ARP question arrives on and the one from which the namespace must
// answer. vh-* is where the host ASKS, so proxy_arp there is never consulted on
// this path, and setting it would be a sysctl that changes nothing.
//
// POSITION: after vg-* is up and addressed — a namespace cannot proxy for a
// segment it has no address on — and before the NAT rule, matching the sequence
// addresses → routes → forwarding → proxy_arp → NAT.
//
// THE WRITE IS NOT TRUSTED; IT IS OBSERVED. `sysctl -w` against a path the
// kernel does not have fails loudly, but the failure mode this step actually
// met is quieter: the interface NAME. `ip link` DISPLAYS a veth as
// `vg-<ns>@ifNN` — the `@peer` is iproute2's display syntax for a visible
// peer — and a live operator who copied that displayed string into
//
//	sysctl -w net.ipv4.conf.vg-<ns>@if59.proxy_arp=1
//
// got "No such file or directory". That proves the DISPLAYED name carries the
// suffix; it proves nothing about the name this function emits, because `@` is
// not an ifname character and the manual run failed precisely for using the
// display string. No argv assertion can settle it either way: a test comparing
// the emitted key to an expected key passes against an interface the kernel does
// not know, which is the defect class that has repeatedly passed here.
//
// So the step reads the value back. `sysctl -n` prints the setting the kernel
// actually holds for that key, and the step fails unless it is 1. Because the
// read-back names the same interface the write named, a wrong name cannot
// survive it: the key does not resolve, the value is not 1, and Egress returns
// a typed ErrEgress instead of a green suite over a FAILED neighbour entry.
//
// THE NAME ITSELF comes from vethGuestName (fitName("vg-", netns), network.go),
// which is the SAME call that produced the `peer name` argument at creation
// (Egress step 1) — not a re-derivation: both read the one `vg` variable Egress
// resolved before the pair was created. When fitName truncates, it is the
// truncated, hash-suffixed name that `ip link add ... peer name` created AND
// that this sysctl path names, because both come from that one call.
//
// NO PROBE BEFORE THE WRITE ON A REPEAT: `sysctl -w` assigns, so a second Egress
// writes the same value, reads it back, and succeeds. The read-back is a
// VERIFICATION of this step's effect, not a presence probe that could suppress
// the write — it runs after it, unconditionally.
//
// UNDO: none, again deliberately. The value lives in the namespace, so
// `ip netns del` takes it with the addresses, the default route and ip_forward;
// running a command inside a namespace that is about to cease to exist would be
// the worse choice.
//
// The sysctl binary is located in Egress before anything is touched, by the same
// early LookPath that covers the namespace forwarding write. A missing binary is
// a typed ErrEgress there, not a silently skipped enable here.
func (n *Network) enableProxyARP(ctx context.Context, netns, vg string) error {
	if _, err := n.run(ctx, []string{"ip", "netns", "exec", netns, "sysctl", "-w", proxyARPKey(vg)}); err != nil {
		return fmt.Errorf("%w: enable proxy ARP on %s inside namespace %s: %w", ErrEgress, vg, netns, err)
	}
	// The verification. `-n` prints the bare value, so the assertion is on the
	// kernel's state and not on sysctl's "key = value" formatting.
	out, err := n.run(ctx, []string{"ip", "netns", "exec", netns, "sysctl", "-n", proxyARPReadKey(vg)})
	if err != nil {
		return fmt.Errorf("%w: read proxy_arp back from %s inside namespace %s: %w", ErrEgress, vg, netns, err)
	}
	if got := strings.TrimSpace(string(out)); got != "1" {
		return fmt.Errorf("%w: proxy ARP on %s inside namespace %s reads %q after the write, "+
			"want \"1\"; the interface name the sysctl path uses is not one the kernel holds "+
			"this setting for (`ip link` displays a veth as %s@<peer>, and the @peer suffix is "+
			"display syntax, not part of the name), so the host's ARP for the guest would go "+
			"unanswered", ErrEgress, vg, netns, got, vg)
	}
	return nil
}

// Egress implements ports.Network.
//
// WHY EVERY SANDBOX GETS ITS OWN /30. A network namespace is its own IPv4
// address space and its own neighbour table, so an address inside one is not a
// collision with the same address inside another. What does NOT stay separate
// is the HOST side: the route back to the guest subnet lives in the root
// namespace keyed by ADDRESS PREFIX, and so do the FORWARD and nat matches. Two
// sandboxes on one /30 therefore have one route with two candidate devices, and
// the kernel picks one:
//
//	10.0.0.2 dev vh-netns-sb-1 INCOMPLETE
//
// is what that looks like — the reply for a packet that left sb-2 delivered
// into sb-1's veth and dropped, with no counter anywhere to show it. The
// guest-side symptom is `ping 10.0.0.1` working (in-namespace) and
// `ping 192.168.1.1` losing every packet.
//
// So both /30s come from subnetFor(att.NetworkID): the TAP segment
// (<n>.0/30, gateway .1, guest .2) and the veth segment (<n>.4/30, namespace
// end .5, host end .6). Every step below reads them from that ONE value.
//
// COLLISION. subnetFor is a pure hash and cannot see what else is live, so two
// NetworkIDs may land on one slot. That is detected here rather than prevented:
// if the host route this sandbox wants already exists on ANOTHER device, the
// subnet belongs to someone else and Egress returns ErrSubnetCollision naming
// the holding device instead of sharing it. A route already present on THIS
// sandbox's own device is the idempotent retry case and still succeeds.
//
// The NAT and FORWARD matches are per subnet for the same reason the route is:
// one MASQUERADE rule can no longer "serve every sandbox", because with unique
// subnets no single match describes them.
//
// The order is fixed:
//
//  1. `ip link add <vh-> type veth peer name <vg->` — the pair in the host.
//  2. `ip link set <vg-> netns <netns>` — move one end in.
//  3. `ip addr add <hostVethIP>/30 dev <vh->` — address the host end.
//  4. `ip link set <vh-> up`.
//  5. `ip netns exec <netns> ip addr add <netnsVethIP>/30 dev <vg->` — address
//     the netns end, without which the namespace cannot reach its peer at all.
//  6. `ip netns exec <netns> ip link set <vg-> up`.
//  7. `ip netns exec <netns> ip route add default via <hostVethIP>` — the
//     namespace's next hop for everything off-link.
//  8. `ip route add <guestNet> dev <vh->` — the HOST's route back to the
//     guest, so a reply that arrives after masquerading is not dropped. The
//     destination is guestRoutePrefix(), which is the GUEST's /30 (the one
//     GuestIP is on), not the veth's, and the step names the device so it
//     works with the peer on another subnet.
//  9. `ip netns exec <netns> sysctl -w net.ipv4.ip_forward=1` — forwarding
//     INSIDE the namespace. The sysctl is per namespace, so step 10 below does
//     not cover the first hop, from the TAP to the veth.
//  10. write 1 to /proc/sys/net/ipv4/ip_forward — forwarding on the host, the
//     second hop, from the veth to the uplink.
//  11. `ip netns exec <netns> sysctl -w net.ipv4.conf.<vg->.proxy_arp=1` — the
//     namespace ANSWERS the host's ARP for the guest. ARP is not routed, so
//     the host's question for the guest's address arrives at <vg->, which does
//     not own it; without this the host's neighbour entry stays FAILED and no
//     reply can be addressed. Only the namespace end needs it (the host is the
//     asker on <vh->), and it goes after <vg-> is addressed and before the rule.
//  12. `<tool>` permits <guestNet> through the FORWARD chain, both directions.
//     <guestNet> is the GUEST's /30, the same value as step 8 and step 13: the
//     packet that is forwarded carries the guest's source address, so a match
//     on any other segment is a rule that is never consulted.
//     A host running a container engine has FORWARD policy DROP with the
//     engine's own chains at the top, so without this both the packet and its
//     reply are dropped before POSTROUTING and the NAT rule never matches —
//     measured as `policy DROP 63 packets` with the MASQUERADE counter at 0
//     while every step above was correct.
//  13. `<tool> -A POSTROUTING -s <guestNet> -o <uplink> -j MASQUERADE`, after a
//     `-C` probe so a repeated Egress does not stack a duplicate.
//
// The rule is deliberately installed LAST. A rule installed before forwarding
// is a rule the kernel refuses to consult, and installing it before the device
// exists would leave it pointing at an uplink it was never checked against.
// The route is installed before it for the same reason from the other side: the
// rule is what makes the reply come back, and the route is what lets the host
// deliver it, so a rule without a route turns every reply into a dropped packet.
//
// The FORWARD permission goes between the two: it needs the veth to exist (it
// is wiring this sandbox, not a host-wide policy), and it must be in place
// before the NAT rule can ever be evaluated.
//
// Every step after the first records what it made, so a failure reverses the
// whole set without leaving a veth, a namespace-resident end, a route, or a
// rule.
func (n *Network) Egress(ctx context.Context, att portsAttachment) (portsAttachment, error) {
	if att.NetworkID == "" {
		return att, fmt.Errorf("%w: attachment has no network id", ErrEgress)
	}

	tool, err := n.firewallTool()
	if err != nil {
		return att, err
	}
	// Located here, with the firewall tool, so a host missing it fails before a
	// veth or a namespace step exists to unwind. The write itself happens later,
	// in sequence with the routes; only the presence check is early.
	if _, err := n.cfg.LookPath("sysctl"); err != nil {
		return att, fmt.Errorf("%w: sysctl is not installed, so IPv4 forwarding cannot be "+
			"enabled inside the sandbox namespace; the sandbox would report healthy and drop "+
			"every packet", ErrEgress)
	}
	up, err := tool.Uplink(ctx, n.run)
	if err != nil {
		return att, fmt.Errorf("%w: %w", ErrEgress, err)
	}

	vh, vg := vethHostName(att.NetworkID), vethGuestName(att.NetworkID)
	subnet, err := subnetFor(att.NetworkID)
	if err != nil {
		return att, err
	}
	vgIP, routeTo := subnet.NetnsVethIP, guestRoutePrefix(subnet)

	// The attachment's TAP segment must be the one this sandbox's own id
	// derives. A mismatch means the caller is handing back an attachment from a
	// different sandbox (or from before the per-sandbox subnets existed), and
	// wiring it to the veth subnet this id derives would leave the host with a
	// route to a guest segment that nothing serves.
	if att.IP != "" && att.IP != subnet.GuestIP {
		return att, fmt.Errorf("%w: attachment guest address %q is not the one this network "+
			"id derives (%q); refusing to wire it", ErrEgress, att.IP, subnet.GuestIP)
	}
	att.IP, att.PrefixLen = subnet.GuestIP, prefixLen

	// Each committed step appends its undo, so a failure unwinds exactly what
	// happened and nothing that did not.
	var undo []func()
	unwind := func() {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
	}

	fail := func(step string, err error) (portsAttachment, error) {
		unwind()
		return att, fmt.Errorf("%w: %s: %w", ErrEgress, step, err)
	}

	if _, err := n.run(ctx, []string{"ip", "link", "add", vh, "type", "veth", "peer", "name", vg}); err != nil {
		return fail("create veth pair", err)
	}
	// From here on the veth exists; every later failure must delete it.
	undo = append(undo, func() {
		// Best effort: the veth may already be gone, and the caller's failure
		// is the one worth reporting.
		_, _ = n.cfg.Runner.Run(context.Background(), "ip", "link", "del", vh)
	})

	if _, err := n.run(ctx, []string{"ip", "link", "set", vg, "netns", att.NetworkID}); err != nil {
		return fail("move veth into namespace", err)
	}
	if _, err := n.run(ctx, []string{"ip", "addr", "add", subnet.HostVethIP + "/" + itoa(vethPrefix), "dev", vh}); err != nil {
		return fail("address the host veth end", err)
	}
	if _, err := n.run(ctx, []string{"ip", "link", "set", vh, "up"}); err != nil {
		return fail("bring the host veth end up", err)
	}
	// The in-namespace end must be ADDRESSED, not merely up. Up with no address
	// gives the namespace no route to its peer, so the guest's off-link packets
	// are dropped by the namespace itself (the fatal first defect).
	if _, err := n.run(ctx, []string{"ip", "netns", "exec", att.NetworkID, "ip", "addr", "add", vgIP + "/" + itoa(vethPrefix), "dev", vg}); err != nil {
		return fail("address the namespace veth end", err)
	}
	if _, err := n.run(ctx, []string{"ip", "netns", "exec", att.NetworkID, "ip", "link", "set", vg, "up"}); err != nil {
		return fail("bring the namespace veth end up", err)
	}

	// The namespace's own way out. `ip addr add` above only produces a
	// connected route to the veth /30; every off-link destination (1.1.1.1 and
	// the rest of the internet) still needs a next hop, and the only one in the
	// namespace is the host peer. This is a SECOND independent "Network
	// unreachable" otherwise.
	//
	// It lives in the namespace, so `ip netns del` removes it with everything
	// else; there is deliberately no explicit teardown for it below, and adding
	// one would run a command inside a namespace that is about to cease to
	// exist.
	if _, err := n.run(ctx, []string{"ip", "netns", "exec", att.NetworkID, "ip", "route", "add", "default", "via", subnet.HostVethIP}); err != nil {
		return fail("add the namespace default route", err)
	}

	// The HOST's way back. A guest packet is masqueraded out of the uplink, the
	// reply arrives at the host, and the host has no route for the guest's /30:
	// the only device that could carry it is this veth, which sits on a
	// different subnet. The reply is dropped and the guest sees "Network
	// unreachable" with every setup step green. The route names the DEVICE, so
	// it works without the peer sharing the guest's subnet.
	//
	// File exists is the desired end state, not a failure: a retried or
	// duplicated Egress must not fail the sandbox over a route it already has.
	// But it is ALSO the answer when the same /30 belongs to another live
	// sandbox (subnetFor is a hash), and that must not be tolerated — so the
	// route's actual device is read back before "File exists" is accepted.
	if _, err := n.run(ctx, []string{"ip", "route", "add", routeTo, "dev", vh}); err != nil {
		if !isRouteExists(err) {
			return fail("add the host route to the guest subnet", err)
		}
		holder, herr := n.hostRouteDevice(ctx, routeTo)
		if herr != nil {
			return fail("read back the host route to the guest subnet", herr)
		}
		if holder != vh {
			// Nothing was created here yet, so nothing needs unwinding beyond
			// what the steps above made.
			unwind()
			if holder == "" {
				return att, fmt.Errorf("%w: subnet %s is already routed on the host by a "+
					"device the kernel will not name (%s returned no matching route), so this "+
					"sandbox (%s) cannot have it; re-id the sandbox",
					ErrSubnetCollision, routeTo, "ip -4 route show "+routeTo, att.NetworkID)
			}
			return att, fmt.Errorf("%w: subnet %s is already routed via %s, so sandbox %s "+
				"(which derives the same /30) would share a host route with it and lose every "+
				"reply; re-id the sandbox", ErrSubnetCollision, routeTo, holder, att.NetworkID)
		}
	}
	undo = append(undo, func() {
		// The route names the device, so it must go before the delete below,
		// which the reverse-order unwind guarantees (this undo was appended
		// after the veth's).
		_, _ = n.cfg.Runner.Run(context.Background(), "ip", "route", "del", routeTo, "dev", vh)
	})

	// The NAMESPACE's forwarding. The sysctl is per namespace, so the host-wide
	// write below does not reach the packet before it crosses the veth: the
	// namespace is where it is first forwarded, from the TAP to the peer, and it
	// starts at 0. It goes after the route (there is no next hop to forward to
	// before it) and before the rule (a rule for packets the namespace has
	// already dropped is a rule that never counts).
	if err := n.enableNetnsForwarding(ctx, att.NetworkID); err != nil {
		return fail("enable IPv4 forwarding inside the namespace", err)
	}

	// Forwarding is host-wide and not restored on teardown: another sandbox,
	// or the operator, may depend on it, and turning it off under a live
	// tenant would be the worse defect.
	if _, err := n.run(ctx, []string{"sh", "-c", "echo 1 > " + procSysForward}); err != nil {
		return fail("enable IPv4 forwarding", err)
	}

	// The namespace's ANSWER to the host's ARP. The host routes the guest's /30
	// to the veth and then ARPs for the guest's own address on it; that
	// broadcast is not routed (ARP does not cross routers), so it arrives at
	// vg-*, which does not own the guest's address and, without this, answers
	// nothing — the host's neighbour entry stays FAILED and no reply can be
	// addressed whatever the counters say. Only the namespace end needs it.
	//
	// It goes after the namespace end is up and addressed (there is no segment
	// to proxy for before that) and before the NAT rule (a rule for a sandbox
	// whose replies the host cannot address is the state measured on the live
	// host). `sysctl -w` is idempotent, so no presence probe; the value dies
	// with `ip netns del`, so there is no undo.
	if err := n.enableProxyARP(ctx, att.NetworkID, vg); err != nil {
		return fail("enable proxy ARP inside the namespace", err)
	}

	// The FILTER half: the packet has to be permitted to be forwarded at all.
	// It goes after the veth and the host route, so the device the traffic
	// arrives on exists and the rules are part of wiring THIS sandbox rather
	// than a host-wide policy someone else owns; and before the masquerade
	// rule, because a NAT rule for a packet the filter table drops is a rule
	// that never matches — the exact state measured on the live host, where
	// FORWARD had policy DROP and had dropped 63 packets while the MASQUERADE
	// counter stayed at 0.
	if err := tool.AddForwardAccept(ctx, n.run, routeTo); err != nil {
		return fail("accept forwarded sandbox traffic", err)
	}
	undo = append(undo, func() {
		// Appended only after AddForwardAccept succeeded, so a failure here is
		// the one that has to be reversed; a partial insert is still reversed
		// by DelForwardAccept, which tolerates a rule that is not there.
		_ = tool.DelForwardAccept(context.Background(), func(ctx context.Context, argv []string) ([]byte, error) {
			return n.cfg.Runner.Run(ctx, argv[0], argv[1:]...)
		}, routeTo)
	})

	if err := tool.AddMasquerade(ctx, n.run, routeTo, up); err != nil {
		return fail("add the masquerade rule", err)
	}

	att.HostPeer = vh
	att.HostPeerIP = subnet.HostVethIP
	return att, nil
}

// hostRouteDevice returns the device the host route to prefix currently leaves
// by, or "" when the kernel answers without naming one.
//
// It is the collision probe: `ip route show` prints `<prefix> dev <dev> ...`,
// and the device is what tells an idempotent retry (this sandbox's own veth)
// from a collision (another sandbox's veth, which has the same prefix because
// subnetFor is a pure hash).
//
// IPv4 ONLY, deliberately: the table is `ip -4 route show` so the answer is the
// v4 route this sandbox cares about and not a same-looking v6 one.
func (n *Network) hostRouteDevice(ctx context.Context, prefix string) (string, error) {
	out, err := n.run(ctx, []string{"ip", "-4", "route", "show", prefix})
	if err != nil {
		return "", err
	}
	return routeDevice(string(out), prefix), nil
}

// routeDevice picks the device from `ip -4 route show <prefix>` output for the
// route whose destination is exactly prefix.
//
// The listing is matched on the DESTINATION token rather than on the first line,
// because `ip route show 10.64.0.0/30` may print more than the exact route, and
// reading the device off an unrelated line would turn a clean insert into a
// spurious collision.
func routeDevice(out, prefix string) string {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 || f[0] != prefix {
			continue
		}
		for i, w := range f {
			if w == "dev" && i+1 < len(f) {
				return f[i+1]
			}
		}
	}
	return ""
}

// firewallTool picks the NAT implementation, preferring iptables and falling
// back to nft. Neither being present is ErrNoFirewallTool naming both.
func (n *Network) firewallTool() (FirewallTool, error) {
	look := n.cfg.LookPath
	var saw []string
	for _, t := range []FirewallTool{iptables{}, nft{}} {
		if _, err := look(t.Name()); err == nil {
			return t, nil
		}
		saw = append(saw, t.Name())
	}
	return nil, fmt.Errorf("%w: neither %s nor %s is installed; the sandbox cannot reach "+
		"the internet without NAT, so this is a host configuration error rather than a "+
		"sandbox one", ErrNoFirewallTool, saw[0], saw[1])
}

// detachRule removes the NAT rule and the FORWARD ACCEPTs for att's subnet. It
// runs BEFORE the namespace is deleted because the rules live in the root
// namespace and would otherwise outlive it. The veth is removed separately,
// AFTER the namespace — see Detach.
//
// All three are removed before the host route too, and that is where they
// belong: the route delete is the step that needs att.HostPeer, and the rules do
// not. A FORWARD ACCEPT left behind would keep this sandbox's /30 forwardable
// for a sandbox that no longer exists — a small widening, but one with no owner
// left to justify it.
func (n *Network) detachRule(ctx context.Context, att portsAttachment, errs *[]error) {
	if att.HostPeer == "" {
		// Egress never ran for this attachment (a create that failed before
		// it, or one recorded before egress existed). Running `iptables -D`
		// now would report a rule that was never installed and turn a clean
		// stop into a Failed sandbox.
		return
	}
	tool, err := n.firewallTool()
	if err != nil {
		// The tool went away between Egress and Detach. A leaked rule is
		// reported rather than hidden.
		*errs = append(*errs, err)
		return
	}
	up, uerr := tool.Uplink(ctx, n.run)
	if uerr != nil {
		*errs = append(*errs, fmt.Errorf("read the default uplink: %w", uerr))
		return
	}
	// The SAME derivation Egress used, from the same id, so the delete names
	// exactly the subnet the insert named.
	subnet, serr := subnetFor(att.NetworkID)
	if serr != nil {
		*errs = append(*errs, serr)
		return
	}
	routeTo := guestRoutePrefix(subnet)
	if derr := tool.DelMasquerade(ctx, n.run, routeTo, up); derr != nil && !isRuleGone(derr) {
		*errs = append(*errs, fmt.Errorf("remove the masquerade rule: %w", derr))
	}
	if derr := tool.DelForwardAccept(ctx, n.run, routeTo); derr != nil && !isRuleGone(derr) {
		*errs = append(*errs, fmt.Errorf("remove the FORWARD ACCEPT rules: %w", derr))
	}
}

// isRouteExists recognises `ip route add` refusing a route that is already
// there, which is the desired end state for a repeated Egress.
func isRouteExists(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "file exists") || strings.Contains(msg, "exclusive")
}

// deleteHostRoute removes the host's route back to the guest subnet. It runs
// BEFORE the veth is deleted: a route naming a device that is about to go is
// not reliably cleaned up by every kernel, and a stale route is a silent
// blackhole for whichever sandbox next derives that /30.
func (n *Network) deleteHostRoute(ctx context.Context, att portsAttachment, veth string, errs *[]error) {
	subnet, err := subnetFor(att.NetworkID)
	if err != nil {
		*errs = append(*errs, err)
		return
	}
	routeTo := guestRoutePrefix(subnet)
	if _, err := n.run(ctx, []string{"ip", "route", "del", routeTo, "dev", veth}); err != nil && !isAlreadyGone(err) && !isRouteGone(err) {
		*errs = append(*errs, fmt.Errorf("delete host route %s dev %s: %w", routeTo, veth, err))
	}
}

// isRouteGone recognises a delete of a route that is not there, which is the
// expected outcome of a second Detach.
func isRouteGone(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such process") ||
		strings.Contains(msg, "cannot find device") ||
		strings.Contains(msg, "no such device")
}

// deleteHostVeth removes the host end of the pair.
func (n *Network) deleteHostVeth(ctx context.Context, veth string, errs *[]error) {
	if _, err := n.run(ctx, []string{"ip", "link", "del", veth}); err != nil && !isAlreadyGone(err) {
		*errs = append(*errs, fmt.Errorf("delete host veth %s: %w", veth, err))
	}
}

// isRuleGone recognises a delete of a rule that is not there, which is the
// expected outcome of a second Detach.
func isRuleGone(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "bad rule") ||
		strings.Contains(msg, "no chain/target/match") ||
		strings.Contains(msg, "does not exist")
}

// masqueradeDeleteCap bounds DelMasquerade's convergence loop.
//
// A single `-D` removes one copy, so a host carrying N copies needs N deletes.
// N should be 1 now that AddMasquerade checks first, but a host that predates
// the check can carry a handful, and a loop with no bound can hang a sandbox
// stop on a firewall frontend that never confirms the delete. Eight is past any
// plausible real-world duplicate count and small enough that a stuck frontend
// fails the stop instead of hanging it.
const masqueradeDeleteCap = 8

// iptables writes the rule with the legacy/nft-compatible frontend. -w waits
// for the xtables lock rather than failing when another sandbox is mid-rule.
type iptables struct{}

func (iptables) Name() string { return "iptables" }

func (iptables) Uplink(ctx context.Context, run runFunc) (string, error) {
	out, err := run(ctx, []string{"ip", "-4", "route", "show", "default"})
	if err != nil {
		return "", fmt.Errorf("read the default route: %w", err)
	}
	return defaultDev(string(out))
}

// masqueradeSpec is the rule body, minus its verb, spelled once so the check,
// the append and the delete cannot name different matches.
func masqueradeSpec(subnet, uplink string) []string {
	return []string{"-s", subnet, "-o", uplink, "-j", "MASQUERADE"}
}

// AddMasquerade installs the SNAT rule for subnet on uplink.
//
// It checks with `-C` first, exactly as AddForwardAccept does: the desired end
// state is ONE rule per subnet, and a bare `-A` stacked a second identical rule
// on every repeated Egress. A live host showed the result —
//
//	ip saddr 10.0.0.0/30 oifname "wlp5s0" masquerade   (37 pkts)
//	ip saddr 10.0.0.0/30 oifname "wlp5s0" masquerade   (0 pkts)
//
// — where the second rule can never match and a teardown that deleted one copy
// left the other behind.
//
// An error from `-C` is read as "not present", not as a failure, for the same
// reason as AddForwardAccept: iptables exits 1 for both a missing rule and an
// unusable table, and refusing to insert on the second would fail the sandbox
// on a host where the rule is simply absent. The `-A` that follows reports the
// real problem.
func (iptables) AddMasquerade(ctx context.Context, run runFunc, subnet, uplink string) error {
	spec := masqueradeSpec(subnet, uplink)
	check := append([]string{"iptables", "-w", "-t", "nat", "-C", "POSTROUTING"}, spec...)
	if _, err := run(ctx, check); err == nil {
		return nil
	}
	add := append([]string{"iptables", "-w", "-t", "nat", "-A", "POSTROUTING"}, spec...)
	_, err := run(ctx, add)
	return err
}

// DelMasquerade removes every copy of the rule for subnet on uplink.
//
// It deletes until `-C` reports the rule gone, not once: teardown has to
// CONVERGE, or a host that already carries duplicates keeps all but one of them
// for the life of the host. The loop is bounded by masqueradeDeleteCap so a
// frontend that never confirms the delete fails the stop rather than hanging it.
//
// A delete that fails because the rule is already gone ends the loop cleanly:
// that is the end state being asked for.
func (iptables) DelMasquerade(ctx context.Context, run runFunc, subnet, uplink string) error {
	spec := masqueradeSpec(subnet, uplink)
	check := append([]string{"iptables", "-w", "-t", "nat", "-C", "POSTROUTING"}, spec...)
	del := append([]string{"iptables", "-w", "-t", "nat", "-D", "POSTROUTING"}, spec...)
	return deleteUntilAbsent(ctx, run, check, del)
}

// deleteUntilAbsent is the shared convergence loop used by both backends.
//
// present is one argv whose success means "at least one copy is still there";
// remove is one argv that removes one copy. It stops when the check fails, when
// the remove reports the rule is gone, or at masqueradeDeleteCap, and the cap
// being reached is an error: the caller must be able to tell a converged delete
// from a stuck one.
func deleteUntilAbsent(ctx context.Context, run runFunc, present, remove []string) error {
	var errs []error
	for i := 0; i < masqueradeDeleteCap; i++ {
		if _, err := run(ctx, present); err != nil {
			// Not present (or unreadable): the end state, or a table the
			// caller will report from the delete below. Either way, stop.
			return nil
		}
		if _, err := run(ctx, remove); err != nil {
			if isRuleGone(err) {
				return nil
			}
			errs = append(errs, err)
			return errors.Join(errs...)
		}
	}
	return fmt.Errorf("the rule is still present after %d deletes: %w", masqueradeDeleteCap, ErrEgress)
}

// forwardAcceptSpecs returns the two FORWARD matches as [direction, subnet]
// pairs: the outbound packet is matched by its SOURCE, the reply by its
// DESTINATION. They are the same match for insert, check and delete, so every
// one of those three commands is built from this one source and cannot name a
// different subnet or direction than the others.
func forwardAcceptSpecs(subnet string) [][2]string {
	return [][2]string{{"-s", subnet}, {"-d", subnet}}
}

// AddForwardAccept permits subnet through the host's FORWARD chain in both
// directions.
//
// -I FORWARD 1, never -A. A host running a container engine has Docker's
// DOCKER-USER and DOCKER-FORWARD jumps at the top of FORWARD and a chain policy
// of DROP behind them; -A appends AFTER those jumps, so the ACCEPT is never
// evaluated and the rule is inert while `iptables -L` shows it looking correct.
// Position 1 is inserted ahead of them, which is the only place the ACCEPT is
// consulted before the DROP.
//
// Each rule is checked with -C first and skipped when already present, in the
// same spirit as isRouteExists for the host route: the desired end state is
// exactly one rule per direction, so a duplicated Egress does not stack a second
// copy that only one Detach will then remove.
//
// An error from -C is read as "not present", not as a failure: iptables exits 1
// for both a missing rule and an unusable table, and refusing to insert on the
// second would fail the sandbox on a host where the rule is simply absent. The
// -I that follows reports the real problem.
func (iptables) AddForwardAccept(ctx context.Context, run runFunc, subnet string) error {
	for _, spec := range forwardAcceptSpecs(subnet) {
		if _, err := run(ctx, []string{"iptables", "-w", "-C", "FORWARD", spec[0], spec[1], "-j", "ACCEPT"}); err == nil {
			continue
		}
		if _, err := run(ctx, []string{"iptables", "-w", "-I", "FORWARD", "1", spec[0], spec[1], "-j", "ACCEPT"}); err != nil {
			return err
		}
	}
	return nil
}

// DelForwardAccept removes both rules, with the same match they were added
// with: -D matches on the specification, so a different subnet or the wrong
// direction would find nothing and leak the other rule.
//
// A rule that is already gone is not an error, and neither is the second: the
// two deletes are independent, so one failing must not skip the other.
func (iptables) DelForwardAccept(ctx context.Context, run runFunc, subnet string) error {
	var errs []error
	for _, spec := range forwardAcceptSpecs(subnet) {
		_, err := run(ctx, []string{"iptables", "-w", "-D", "FORWARD", spec[0], spec[1], "-j", "ACCEPT"})
		if err != nil && !isRuleGone(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// nft writes the same rule in the nft frontend's own table.
type nft struct{}

func (nft) Name() string { return "nft" }

func (nft) Uplink(ctx context.Context, run runFunc) (string, error) {
	out, err := run(ctx, []string{"ip", "-4", "route", "show", "default"})
	if err != nil {
		return "", fmt.Errorf("read the default route: %w", err)
	}
	return defaultDev(string(out))
}

// masqueradeRuleBody is the nft rule body for the SNAT rule, spelled once so
// the list, the add and the delete cannot name different matches.
func masqueradeRuleBody(subnet, uplink string) []string {
	return []string{"ip", "saddr", subnet, "oifname", uplink, "masquerade"}
}

// listPostrouting returns the `ip aiboxd postrouting` chain with its handles,
// which is what chainHasRule inspects. A chain that does not exist yet exits
// non-zero; the caller reads that as "no rules", not as a failure, because that
// is the first-run state.
func listPostrouting(ctx context.Context, run runFunc) ([]byte, error) {
	return run(ctx, []string{"nft", "-a", "list", "chain", "ip", "aiboxd", "postrouting"})
}

// AddMasquerade installs the SNAT rule for subnet on uplink, once.
//
// nft has no deduplication at all — a rule added twice IS two rules — so the
// same `-a list chain` + chainHasRule check AddForwardAccept already uses is the
// only thing that makes a repeated Egress idempotent here.
func (nft) AddMasquerade(ctx context.Context, run runFunc, subnet, uplink string) error {
	_, err := run(ctx, []string{"nft", "add", "table", "ip", "aiboxd"})
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "exists") {
		return err
	}
	if _, err := run(ctx, []string{"nft", "add", "chain", "ip", "aiboxd", "postrouting",
		"{", "type", "nat", "hook", "postrouting", "priority", "100", ";", "}"}); err != nil &&
		!strings.Contains(strings.ToLower(err.Error()), "exists") {
		return err
	}
	body := masqueradeRuleBody(subnet, uplink)
	if out, err := listPostrouting(ctx, run); err == nil && chainHasRule(out, body) {
		return nil
	}
	_, err = run(ctx, append([]string{"nft", "add", "rule", "ip", "aiboxd", "postrouting"}, body...))
	return err
}

// DelMasquerade removes every copy of the rule for subnet on uplink.
//
// `nft delete rule <body>` removes one copy, so the delete repeats until the
// chain listing no longer contains the body, bounded like the iptables path.
// A chain that does not exist is the converged end state, not an error.
func (nft) DelMasquerade(ctx context.Context, run runFunc, subnet, uplink string) error {
	body := masqueradeRuleBody(subnet, uplink)
	present := func(ctx context.Context, run runFunc) error {
		out, err := listPostrouting(ctx, run)
		if err != nil {
			return err
		}
		if !chainHasRule(out, body) {
			return errors.New("nft: the rule is not in the chain")
		}
		return nil
	}
	remove := append([]string{"nft", "delete", "rule", "ip", "aiboxd", "postrouting"}, body...)
	for i := 0; i < masqueradeDeleteCap; i++ {
		if err := present(ctx, run); err != nil {
			return nil
		}
		if _, err := run(ctx, remove); err != nil {
			if isRuleGone(err) {
				return nil
			}
			return err
		}
	}
	return fmt.Errorf("the nft rule is still present after %d deletes: %w", masqueradeDeleteCap, ErrEgress)
}

// AddForwardAccept mirrors AddMasquerade exactly, because the two are the same
// NAT/filter pair and splitting them across differently shaped structures would
// leave the rule in a chain whose hook was never declared:
//
//	table  — the same `ip aiboxd` table, created once and shared
//	chain  — a typed hook chain, `type filter hook forward`, the filter
//	         counterpart of the masquerade chain's postrouting hook
//	rule   — the same match, `ip saddr` for the outbound packet and `ip daddr`
//	         for the reply
//
// There is deliberately no `priority` argument, unlike the nat chain. The nat
// hook's priority decides whether the rule sees the packet before or after
// other nat rules, and 100 is the standard postrouting slot. nft's forward hook
// has no equivalent ordering hazard for this rule: the chain only ever accepts,
// so wherever the kernel evaluates it, a packet it matches is permitted.
//
// Idempotency uses nft's own semantics: a rule added twice is two rules, so the
// chain is listed first and a rule already present is skipped. `nft list chain`
// exits non-zero for a chain that does not exist yet, which is the first-run
// case and means "not present", not a failure.
func (nft) AddForwardAccept(ctx context.Context, run runFunc, subnet string) error {
	if _, err := run(ctx, []string{"nft", "add", "table", "ip", "aiboxd"}); err != nil &&
		!strings.Contains(strings.ToLower(err.Error()), "exists") {
		return err
	}
	if _, err := run(ctx, []string{"nft", "add", "chain", "ip", "aiboxd", "forward",
		"{", "type", "filter", "hook", "forward", ";", "}"}); err != nil &&
		!strings.Contains(strings.ToLower(err.Error()), "exists") {
		return err
	}
	for _, dir := range []string{"saddr", "daddr"} {
		body := []string{"ip", dir, subnet, "accept"}
		if out, err := run(ctx, []string{"nft", "-a", "list", "chain", "ip", "aiboxd", "forward"}); err == nil &&
			chainHasRule(out, body) {
			continue
		}
		if _, err := run(ctx, append([]string{"nft", "add", "rule", "ip", "aiboxd", "forward"}, body...)); err != nil {
			return err
		}
	}
	return nil
}

// DelForwardAccept deletes both rules, tolerating one that is already gone.
func (nft) DelForwardAccept(ctx context.Context, run runFunc, subnet string) error {
	var errs []error
	for _, dir := range []string{"saddr", "daddr"} {
		_, err := run(ctx, []string{"nft", "delete", "rule", "ip", "aiboxd", "forward",
			"ip", dir, subnet, "accept"})
		if err != nil && !isRuleGone(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// chainHasRule reports whether nft's chain listing already contains a rule with
// exactly want as its BODY (the part after `nft add rule <table> <chain>`).
//
// The listing prints a handle comment before the body of each rule, and
// `ip saddr 10.0.0.0/30 accept` is a whole run of tokens, so a space-delimited
// containment test on the normalised line is exact enough to tell "already
// there" from "not there" without parsing nft's comment syntax.
func chainHasRule(out []byte, want []string) bool {
	needle := " " + strings.Join(want, " ") + " "
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(" "+strings.Join(strings.Fields(line), " ")+" ", needle) {
			return true
		}
	}
	return false
}

// runFunc is the package's command seam, named here so the firewall tools do
// not depend on *Network. It matches Network.run's shape so a method value can
// be passed directly.
type runFunc = func(ctx context.Context, argv []string) ([]byte, error)

// defaultDev extracts the device from `ip -4 route show default` output,
// e.g. "default via 192.168.1.1 dev wlp2s0 proto dhcp metric 600".
//
// An empty result is an error rather than a guess: masquerading on the wrong
// interface silently drops every reply.
func defaultDev(out string) (string, error) {
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		for i, w := range f {
			if w == "dev" && i+1 < len(f) {
				return f[i+1], nil
			}
		}
	}
	return "", errors.New("no default route: the host has no uplink to masquerade on")
}

// portsAttachment aliases the domain attachment so the signatures read without
// repeating the ports prefix.
type portsAttachment = ports.Attachment
