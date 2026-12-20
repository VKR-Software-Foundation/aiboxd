package network

import (
	"context"

	"aiboxd/internal/contexts/sandbox/model"
)

// Egress implements sandboxports.Network's egress step by delegating to the egress
// slice, which owns the host-side sequence, the forwarding writes, the proxy
// ARP verification and the teardown.
//
// See egress.Egress.Egress for the step-by-step order and the defect each step
// exists to prevent; this method is only the wiring.
func (n *Network) Egress(ctx context.Context, att model.Attachment) (model.Attachment, error) {
	return n.egress.Egress(ctx, att)
}
