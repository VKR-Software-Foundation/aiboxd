package egress

import (
	"context"
	"fmt"
	"os"
	"strings"

	"aiboxd/internal/adapters/outbound/network/ports"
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
// There are NO address constants here. naming.SubnetFor derives both /30s from
// the sandbox's NetworkID; every consumer in this package reads them from the
// one naming.Subnet value Egress resolves at the top, so there is exactly one
// spelling of each address on this path.
//
// guestRoutePrefix (naming.GuestRoutePrefix) is that choke point's name: the
// HOST ROUTE destination and every firewall match (MASQUERADE, and both FORWARD
// ACCEPTs) are built from it, so they cannot name different networks.

// vethPrefix is the veth pair's prefix length. It is the same /30 shape as the
// TAP's, on its own two addresses.
const vethPrefix = 30

// ProcSysForward is the sysctl file, written directly rather than through
// `sysctl -w`: it is the kernel's interface, it exists on every host that can
// run a netns, and a missing `sysctl` binary would otherwise look like a
// successful enable.
//
// The same write INSIDE a namespace deliberately does not use this path. See
// enableNetnsForwarding.
const ProcSysForward = "/proc/sys/net/ipv4/ip_forward"

// fileWriter is an optional seam for writing a file directly. The test
// recorder implements it so a direct procfs write stays observable without
// touching the host; production runners fall back to os.WriteFile.
type fileWriter interface {
	WriteFile(path string, data []byte, perm os.FileMode) error
}

// writeForwarding enables IPv4 forwarding on the host by writing the procfs
// file directly, without a shell redirect or an external binary.
func (e *Egress) writeForwarding() error {
	const data = "1"
	if w, ok := e.Runner.(fileWriter); ok {
		return w.WriteFile(ProcSysForward, []byte(data), 0)
	}
	return os.WriteFile(ProcSysForward, []byte(data), 0)
}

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
func (e *Egress) enableNetnsForwarding(ctx context.Context, netns string) error {
	if _, err := e.run(ctx, []string{"ip", "netns", "exec", netns, "sysctl", "-w", netnsForwardKey}); err != nil {
		return fmt.Errorf("%w: enable IPv4 forwarding inside namespace %s: %w", ports.ErrEgress, netns, err)
	}
	return nil
}

// ProxyARPKey is the interface-scoped ARP-proxy sysctl for the namespace's veth
// end, spelled the way `sysctl` accepts it: dotted, no /proc/sys prefix.
//
// proxy_arp_pvlan, arp_ignore and arp_announce are deliberately absent: only
// proxy_arp=1 was measured against the live sandbox, and an unmeasured sysctl is
// a change nobody can attribute to a packet.
func ProxyARPKey(vg string) string {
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
// THE NAME ITSELF comes from naming.VethGuestName (FitName("vg-", netns)), which
// is the SAME call that produced the `peer name` argument at creation (Egress
// step 1) — not a re-derivation: both read the one `vg` variable Egress resolved
// before the pair was created. When FitName truncates, it is the truncated,
// hash-suffixed name that `ip link add ... peer name` created AND that this
// sysctl path names, because both come from that one call.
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
func (e *Egress) enableProxyARP(ctx context.Context, netns, vg string) error {
	if _, err := e.run(ctx, []string{"ip", "netns", "exec", netns, "sysctl", "-w", ProxyARPKey(vg)}); err != nil {
		return fmt.Errorf("%w: enable proxy ARP on %s inside namespace %s: %w", ports.ErrEgress, vg, netns, err)
	}
	// The verification. `-n` prints the bare value, so the assertion is on the
	// kernel's state and not on sysctl's "key = value" formatting.
	out, err := e.run(ctx, []string{"ip", "netns", "exec", netns, "sysctl", "-n", proxyARPReadKey(vg)})
	if err != nil {
		return fmt.Errorf("%w: read proxy_arp back from %s inside namespace %s: %w", ports.ErrEgress, vg, netns, err)
	}
	if got := strings.TrimSpace(string(out)); got != "1" {
		return fmt.Errorf("%w: proxy ARP on %s inside namespace %s reads %q after the write, "+
			"want \"1\"; the interface name the sysctl path uses is not one the kernel holds "+
			"this setting for (`ip link` displays a veth as %s@<peer>, and the @peer suffix is "+
			"display syntax, not part of the name), so the host's ARP for the guest would go "+
			"unanswered", ports.ErrEgress, vg, netns, got, vg)
	}
	return nil
}
