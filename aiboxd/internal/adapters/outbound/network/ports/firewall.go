package ports

import (
	"context"
)

// FirewallTool writes the NAT and FORWARD rules for one sandbox. The two
// implementations are the only place iptables and nft differ; everything above
// them is the same sequence.
type FirewallTool interface {
	// Uplink returns the host interface carrying the default route at the
	// moment it is called. Egress calls it once when installing rules and
	// records the device it used on the attachment (and in memory), so teardown
	// deletes the rule that was actually inserted even if the host switches
	// uplink later or the process restarts. Teardown falls back to calling
	// Uplink only when no recorded uplink is available (for example, an
	// attachment persisted before uplink was stored).
	Uplink(ctx context.Context, run RunFunc) (string, error)
	// AddMasquerade installs the SNAT rule for subnet on uplink.
	AddMasquerade(ctx context.Context, run RunFunc, subnet, uplink string) error
	// DelMasquerade removes every copy of the rule for subnet on the given
	// uplink. It must tolerate a rule that is already gone.
	DelMasquerade(ctx context.Context, run RunFunc, subnet, uplink string) error
	// AddForwardAccept lets subnet traverse the FORWARD chain in BOTH
	// directions, and must not stack a duplicate on a repeated call.
	//
	// This is separate from the masquerade rule because it is a different
	// table and a different decision: the NAT rule rewrites the source address
	// as the packet leaves, but the packet must first be PERMITTED to be
	// forwarded at all, and a denied packet never reaches POSTROUTING. A host
	// running a container engine has FORWARD policy DROP with the engine's own
	// chains at the top, so without this both directions are dropped while
	// every address, route and forwarding flag is correct.
	//
	// BOTH directions, because they are two different packets: -s matches the
	// outbound packet and -d matches the reply.
	AddForwardAccept(ctx context.Context, run RunFunc, subnet string) error
	// DelForwardAccept removes every copy of both rules. It must converge and
	// tolerate rules that are already gone, for the same reason DelMasquerade
	// must, and it must not delete when the rules are absent.
	DelForwardAccept(ctx context.Context, run RunFunc, subnet string) error
	// Name is the tool's executable name, for error messages.
	Name() string
}
