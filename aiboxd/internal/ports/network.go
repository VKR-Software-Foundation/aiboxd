package ports

import (
	"context"

	"aiboxd/internal/domain"
)

// Attachment is what the network gives a VM: the namespace identity, the TAP
// name the VMM binds, and the addressing the TAP serves. It is the domain's
// value object, aliased here so adapters and use cases name the same type.
type Attachment = domain.Attachment

// Network creates and destroys VM network plumbing.
type Network interface {
	// Attach creates a netns and a TAP for sandboxID and returns the
	// attachment.
	//
	// The TAP MUST be created owned by the uid the VMM runs as. A root-created
	// TAP with no owner leaves the unprivileged VMM without CAP_NET_ADMIN, and
	// its tun attach fails with EPERM (README constraint 3).
	//
	// Attach must report the link administratively up from the link's admin
	// flag list, never from operstate: until a process holds the tun fd the
	// link reports NO-CARRIER, so any pre-boot assertion that reads carrier is
	// a guaranteed false failure (README constraint 6).
	Attach(ctx context.Context, sandboxID string) (Attachment, error)
	// Carrier waits until the TAP named by att reports LOWER_UP, the carrier
	// flag, and fails once a bounded budget expires.
	//	// It MUST be called AFTER Runtime.Boot, and that ordering is not a
	// preference: a TAP has no carrier until a process holds its tun fd, and
	// that process is the VMM. Between Attach and Boot nothing holds the fd,
	// so a Carrier call placed there is a guaranteed timeout rather than a slow
	// path. LOWER_UP specifically, never UP: the adapter brings the link up
	// administratively while creating it, and "LOWER_UP" contains "UP", so a
	// check for UP both proves nothing about the VMM and cannot fail.
	Carrier(ctx context.Context, att Attachment) error
	// Egress wires the sandbox to the internet: a veth whose peer is on the
	// host, IPv4 forwarding, and a masquerade rule for the sandbox's /30 on
	// the host's default uplink.
	//
	// It is a SEPARATE step from Attach and runs AFTER Carrier, because it
	// needs the guest's NIC to be carrying traffic before it is worth NATing
	// it, and because a failure here must be compensated without discarding a
	// netns and TAP that are known good.
	//
	// It returns the attachment with HostPeer and HostPeerIP set, and the
	// caller MUST persist that value: Detach finds the veth through it, and an
	// attachment stored without it leaks the device and the rule.
	//
	// A host with neither iptables nor nft is a hard error (ErrNoFirewallTool
	// in the network adapter), never a silent success: a sandbox with no
	// egress must not report itself healthy.
	Egress(ctx context.Context, att Attachment) (Attachment, error)
	// Detach removes the TAP and netns. It must be safe to call for an
	// attachment that is already gone.
	Detach(ctx context.Context, att Attachment) error
}
