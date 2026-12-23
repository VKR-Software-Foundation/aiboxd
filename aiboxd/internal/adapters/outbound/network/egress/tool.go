package egress

import (
	"context"
	"fmt"
	"strings"

	"aiboxd/internal/adapters/outbound/network/firewall"
	"aiboxd/internal/adapters/outbound/network/ports"
)

// The lookup Egress needs from the host: which NAT implementation exists.

// firewallTool is the interface egress uses, aliased so the call sites read
// without repeating the ports prefix.
type firewallTool = ports.FirewallTool

// firewallTool picks the NAT implementation, preferring nft and falling back
// to iptables only when nft is unavailable. Neither being present is
// ErrNoFirewallTool naming both in preference order.
//
// A pinned Firewall wins: that is the test seam, and it is deliberately the same
// field the zero value leaves nil so production keeps asking the host.
func (e *Egress) firewallTool() (ports.FirewallTool, error) {
	if e.Firewall != nil {
		return e.Firewall, nil
	}
	look := e.LookPath
	var saw []string
	for _, t := range []ports.FirewallTool{firewall.NFT(), firewall.IPTables()} {
		if _, err := look(t.Name()); err == nil {
			return t, nil
		}
		saw = append(saw, t.Name())
	}
	return nil, fmt.Errorf("%w: neither %s nor %s is installed; the sandbox cannot reach "+
		"the internet without NAT, so this is a host configuration error rather than a "+
		"sandbox one", ports.ErrNoFirewallTool, saw[0], saw[1])
}

// hostRouteDevice returns the device the host route to prefix currently leaves
// by, or "" when the kernel answers without naming one.
//
// It is the collision probe: `ip route show` prints `<prefix> dev <dev> ...`,
// and the device is what tells an idempotent retry (this sandbox's own veth)
// from a collision (another sandbox's veth, which has the same prefix because
// SubnetFor is a pure hash).
//
// IPv4 ONLY, deliberately: the table is `ip -4 route show` so the answer is the
// v4 route this sandbox cares about and not a same-looking v6 one.
func (e *Egress) hostRouteDevice(ctx context.Context, prefix string) (string, error) {
	out, err := e.run(ctx, []string{"ip", "-4", "route", "show", prefix})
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
