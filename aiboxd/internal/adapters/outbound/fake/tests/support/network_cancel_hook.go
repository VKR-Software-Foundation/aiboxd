package support

import (
	"context"
	"sync"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/sandbox"
)

// CancellingNetwork wraps a *fake.Network and cancels a context when the Network
// call named by OnCall runs. It reproduces a client disconnect in the middle of
// a create: by the time the compensation runs, the request context it would
// otherwise inherit is already cancelled.
//
// Only the hook is added here; every other method is the wrapped Network's own,
// and the trigger is checked BEFORE the wrapped call so the cancel is visible
// to it as well.
type CancellingNetwork struct {
	*fake.Network
	// OnCall is the call label that triggers the cancel, e.g.
	// "network.Carrier" — the last network step before the boot waits.
	OnCall string
	// OnRun is the error the triggering call returns after cancelling.
	OnRun error

	mu     sync.Mutex
	cancel func()
	fired  bool
}

// Arm installs the cancel function the trigger fires. It is separate from
// construction because the context is created after the wrapper is wired.
func (n *CancellingNetwork) Arm(cancel func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.cancel = cancel
	n.fired = false
}

// Fired reports whether the trigger has run, which is what makes a test's
// "the cancellation really happened" assertion non-vacuous.
func (n *CancellingNetwork) Fired() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.fired
}

func (n *CancellingNetwork) trigger(label string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if label != n.OnCall || n.fired {
		return nil
	}
	n.fired = true
	if n.cancel != nil {
		n.cancel()
	}
	return n.OnRun
}

// Carrier cancels the armed context, then runs the wrapped call.
func (n *CancellingNetwork) Carrier(ctx context.Context, att sandbox.Attachment) error {
	if err := n.trigger("network.Carrier"); err != nil {
		n.Rec.Record("network.Carrier")
		return err
	}
	return n.Network.Carrier(ctx, att)
}

// Attach is the trigger on the attach step, so a teardown that follows the
// attach sees a request that ended before it.
func (n *CancellingNetwork) Attach(ctx context.Context, sandboxID string) (sandbox.Attachment, error) {
	if err := n.trigger("network.Attach"); err != nil {
		n.Rec.Record("network.Attach")
		return sandbox.Attachment{}, err
	}
	return n.Network.Attach(ctx, sandboxID)
}

// Detach is the trigger on the teardown step itself: the call runs, and the
// cancellation is visible to every step after it (Preserve, above all).
func (n *CancellingNetwork) Detach(ctx context.Context, att sandbox.Attachment) error {
	err := n.Network.Detach(ctx, att)
	_ = n.trigger("network.Detach")
	return err
}

// Egress is the same trigger on the egress step, for a caller that wants the
// cancellation earlier in the boot.
func (n *CancellingNetwork) Egress(ctx context.Context, att sandbox.Attachment) (sandbox.Attachment, error) {
	if err := n.trigger("network.Egress"); err != nil {
		n.Rec.Record("network.Egress")
		return att, err
	}
	return n.Network.Egress(ctx, att)
}

var _ sandbox.Network = (*CancellingNetwork)(nil)
