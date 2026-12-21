package launch

import (
	"context"
	"time"
)

// CleanupContext returns ctx without its cancellation, bounded by
// cleanupBudget.
//
// Cleanup must not be skipped because the caller gave up: a create whose
// request context was cancelled has still staged a jail and may have started a
// process, and neither goes away by being ignored. Kept as a function so a test
// can observe the bound without sleeping for it.
func CleanupContext(ctx context.Context) context.Context {
	d, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupBudget)
	_ = cancel // the deadline bounds it; the timer is released when d is done
	return d
}

// cleanupBudget bounds every cleanup that runs on a context the caller may
// already have cancelled: stop's kill(syscall.Kill) is instantaneous, and the
// only wait it covers is for the kernel to reap a SIGKILL. Thirty seconds is far
// past that, and small enough that a wedged process fails the cleanup instead of
// hanging a daemon shutdown.
const cleanupBudget = 30 * time.Second
