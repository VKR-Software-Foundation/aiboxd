package fake

import (
	"aiboxd/internal/contexts/sandbox"
	"context"
	"crypto/sha256"
	"fmt"
)

// Network fakes netns + TAP creation.
type Network struct {
	Rec *Recorder

	attachErr  error
	carrierErr error
	egressErr  error
	detachErr  error

	attached []sandbox.Attachment
	carriers []sandbox.Attachment
	egresses []sandbox.Attachment
	detached []sandbox.Attachment
}

func NewNetwork(rec *Recorder) *Network { return &Network{Rec: rec} }

// FailAttach makes every subsequent Attach return err.
func (n *Network) FailAttach(err error) { n.attachErr = err }

// FailCarrier makes every subsequent Carrier return err.
func (n *Network) FailCarrier(err error) { n.carrierErr = err }

// FailEgress makes every subsequent Egress return err.
func (n *Network) FailEgress(err error) { n.egressErr = err }

// FailDetach makes every subsequent Detach return err.
func (n *Network) FailDetach(err error) { n.detachErr = err }

func (n *Network) Attach(_ context.Context, sandboxID string) (sandbox.Attachment, error) {
	n.Rec.Record("network.Attach")
	if n.attachErr != nil {
		return sandbox.Attachment{}, n.attachErr
	}
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID: "netns-" + sandboxID,
		TAP:       "tap-" + sandboxID,
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       MacForSandbox(sandboxID),
	})
	if err != nil {
		return sandbox.Attachment{}, err
	}
	n.attached = append(n.attached, att)
	return att, nil
}

// MacForSandbox is the address the fake advertises for sandboxID. It is
// deterministic so a test can predict it, and it carries the
// locally-administered bit in the first octet (0x02) so a real adapter
// generating the same way can never collide with a vendor OUI.
func MacForSandbox(sandboxID string) string {
	sum := sha256.Sum256([]byte(sandboxID))
	return fmt.Sprintf("02:fc:%02x:%02x:%02x:%02x", sum[0], sum[1], sum[2], sum[3])
}

// Carrier fakes the post-boot LOWER_UP wait. The fake has no TAP, so it never
// waits: it records the call, which is what lets the ordering test prove the
// use case asks for carrier after Boot and before the agent is ready.
func (n *Network) Carrier(_ context.Context, att sandbox.Attachment) error {
	n.Rec.Record("network.Carrier")
	n.carriers = append(n.carriers, att)
	if n.carrierErr != nil {
		return n.carrierErr
	}
	return nil
}

// Egress fakes the host-side egress wiring. It records the call and returns
// att with the host peer fields set, the way the real adapter does, so a caller
// that persists the result can be asserted on.
func (n *Network) Egress(_ context.Context, att sandbox.Attachment) (sandbox.Attachment, error) {
	n.Rec.Record("network.Egress")
	n.egresses = append(n.egresses, att)
	if n.egressErr != nil {
		return att, n.egressErr
	}
	withPeer, err := att.WithHostPeer("vh-"+att.NetworkID(), "10.0.1.2")
	if err != nil {
		return att, err
	}
	return withPeer, nil
}

func (n *Network) Detach(_ context.Context, att sandbox.Attachment) error {
	n.Rec.Record("network.Detach")
	n.detached = append(n.detached, att)
	if n.detachErr != nil {
		return n.detachErr
	}
	return nil
}

// Attached returns the attachments handed out, in order.
func (n *Network) Attached() []sandbox.Attachment {
	out := make([]sandbox.Attachment, len(n.attached))
	copy(out, n.attached)
	return out
}

// Carriers returns the attachments Carrier was called with, in order.
func (n *Network) Carriers() []sandbox.Attachment {
	out := make([]sandbox.Attachment, len(n.carriers))
	copy(out, n.carriers)
	return out
}

// Egresses returns the attachments Egress was called with, in order.
func (n *Network) Egresses() []sandbox.Attachment {
	out := make([]sandbox.Attachment, len(n.egresses))
	copy(out, n.egresses)
	return out
}

// Detached returns the attachments passed to Detach, in order.
func (n *Network) Detached() []sandbox.Attachment {
	out := make([]sandbox.Attachment, len(n.detached))
	copy(out, n.detached)
	return out
}

var _ sandbox.Network = (*Network)(nil)
