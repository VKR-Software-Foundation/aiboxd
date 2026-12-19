package app

import (
	"context"
	"time"
)

// teardownTimeout bounds the work a teardown does on a context of its own.
//
// It is generous compared to the request it outlives: a VMM kill, a netns
// deletion and a rename are each host-local, and the bound exists only so a
// wedged kernel call cannot pin a goroutine forever. Five seconds is the
// guest flush's budget; the teardown gets three of those.
const teardownTimeout = 15 * time.Second

// teardown returns a context for work that must finish even when the request
// that started it has gone away.
//
// A stop, a snapshot, a create's compensation and a resume's compensation all
// undo state the HOST holds — a VMM, a netns, a disk — and the client that asked
// for the operation has no bearing on whether that state exists. Inheriting the
// request context meant a client hang-up reached Detach, Preserve and Discard as
// context.Canceled: the teardown recorded a failure it never attempted, and the
// stop path then read that failure as "the network outlived the VM" and
// discarded the only resumable disk there was.
//
// The parent's VALUES are kept (a logger or a trace id rides through), only its
// cancellation is dropped. The result is still bounded, so a hung teardown is a
// timeout rather than a leak.
func teardown(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), teardownTimeout)
}
