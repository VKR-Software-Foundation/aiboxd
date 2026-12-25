package egress

import (
	"context"
	"fmt"
	"strings"

	"aiboxd/internal/adapters/outbound/network/firewall"
	"aiboxd/internal/adapters/outbound/network/ports"
)

// The lookup Egress needs from the host: which NAT implementation exists, and
// which frontend the configured `firewall-backend` resolves to.

// firewallTool is the interface egress uses, aliased so the call sites read
// without repeating the ports prefix.
type firewallTool = ports.FirewallTool

// firewallTool picks the NAT implementation from the configured backend.
//
// The default is `auto`, which PROBES the host and prefers iptables when both
// frontends exist: iptables' `-I FORWARD 1` inserts ahead of a DROP policy in the
// one chain that policy sits in, while an nft base-chain accept cannot override a
// later base chain's drop (nft(8)). See firewall.Detect for the whole argument.
//
// An explicit "iptables" or "nft" is honoured but must be installed: silently
// switching to the other frontend would change what the operator configured.
// Anything else is refused by name, with the accepted values listed.
//
// A pinned Firewall wins over all of it: that is the test seam, and it is
// deliberately the same field the zero value leaves nil so production keeps asking
// the host.
func (e *Egress) firewallTool() (ports.FirewallTool, error) {
	if e.Firewall != nil {
		return e.Firewall, nil
	}
	switch e.FirewallBackend {
	case firewall.BackendIPTables:
		if err := e.requireTool(firewall.BackendIPTables); err != nil {
			return nil, err
		}
		return firewall.IPTables(), nil
	case firewall.BackendNFT:
		if err := e.requireTool(firewall.BackendNFT); err != nil {
			return nil, err
		}
		return firewall.NFT(), nil
	case "", firewall.BackendAuto:
		detected, err := firewall.Detect(e.LookPath)
		if err != nil {
			return nil, err
		}
		if detected == firewall.BackendNFT {
			return firewall.NFT(), nil
		}
		return firewall.IPTables(), nil
	default:
		return nil, fmt.Errorf("%w: firewall-backend %q is not a backend (want %q, %q or %q)",
			ports.ErrInvalidConfig, e.FirewallBackend,
			firewall.BackendAuto, firewall.BackendIPTables, firewall.BackendNFT)
	}
}

// requireTool fails when an explicitly configured backend is not installed. The
// error wraps ErrNoFirewallTool because that is the failure a caller branches on
// ("the host cannot NAT"), and it names the one tool the operator asked for rather
// than both.
func (e *Egress) requireTool(name string) error {
	if _, err := e.LookPath(name); err != nil {
		return fmt.Errorf("%w: firewall-backend is set to %q but %s is not installed",
			ports.ErrNoFirewallTool, name, name)
	}
	return nil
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
