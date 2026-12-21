package ready

import (
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/adapters/outbound/runtime/kata/transport"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"fmt"
	"time"
)

// DefaultWaitReadyBudget bounds Wait when WaitBudget is zero.
//
// It comes from the demo, not from a guess: demo/jailer-net/run.sh waits
// 10s (seq 1 100 × sleep 0.1, run.sh's vsock-socket poll) for the vsock socket to appear
// before it dies, and then waits again before probing. The demo also measured
// 2-3s boot-to-target. 10s is therefore the bound the proven run used for the
// guest to become ready, and the observed failure — a refusal at 0.33s of guest
// uptime — fits inside it with room to spare.
const DefaultWaitReadyBudget = 10 * time.Second

// WaitReadyInitialBackoff and WaitReadyMaxBackoff are the backoff ends.
//
// The first attempt is immediate, so these bound the sleeps BETWEEN attempts.
// 50ms is short because a healthy agent answers soon after init and the cost of
// an extra attempt is one socket dial; 250ms is the cap because an uncapped
// doubling sleep would make the last wait of a multi-second budget seconds long
// and push the next dial out well past the moment the agent became ready.
const (
	WaitReadyInitialBackoff = 50 * time.Millisecond
	WaitReadyMaxBackoff     = 250 * time.Millisecond
)

// Clock is the two operations Wait needs from time: wait, and account for
// the time already spent. Both are injected so tests never sleep a real budget.
type Clock interface {
	// Sleep waits for d or until ctx is done, whichever comes first.
	Sleep(d time.Duration)
	// Since reports the elapsed time from start.
	Since(start time.Time) time.Duration
}

// RealClock is the production clock.
//
// It carries no context: the caller selects on ctx's Done alongside the wait, so
// a cancellation is observed even when the sleep is real. That is why the
// interface takes no context — a clock that had to know about cancellation
// would need a fake one in every test that only wants the delays.
type RealClock struct{}

// Sleep implements Clock.
func (RealClock) Sleep(d time.Duration) {
	if d > 0 {
		time.Sleep(d)
	}
}

// Since implements Clock.
func (RealClock) Since(start time.Time) time.Duration { return time.Since(start) }

// Deps are the seams Wait uses: the budget, the dial and the clock.
type Deps struct {
	Budget time.Duration
	Dial   func(context.Context, ports.Machine) (*transport.Client, error)
	Clock  Clock
}

// Wait blocks until the guest's agent answers, retrying until the budget
// expires.
//
// It is the one verb whose contract is "wait", and it used to perform exactly
// one dial and one Check — it did not wait, it probed. The first real microVM
// proved what that costs: the guest was healthy (vda/vdb enumerated, TUN/TAP up,
// vsock device notified, PF_VSOCK registered) and the client still failed with
//
//	kata transport: vsock handshake failed: muxer closed the connection without
//	replying for guest port 1024
//
// while the guest's kernel log was at 0.33s. kata-agent binds after init, which
// the demo measured at 2-3s; the demo itself waits 10s for the vsock socket
// (run.sh's vsock-socket poll). The refusal was a transient, and nothing retried it.
//
// EVERY ATTEMPT IS RETRIED WHOLE — dial, CONNECT/OK handshake, grpc.Health
// Check — because each is the part that can be transient and they fail in
// different places:
//
//   - the muxer socket may not exist yet (dial: ENOENT),
//   - the socket may exist with no guest listener behind it (the muxer closes
//     without replying: transport.ErrHandshake / errNoReply),
//   - the agent may accept the connection before grpc.Health serves.
//
// Retrying only the dial would miss the third; retrying only the Check would
// miss the first two.
//
// READINESS is still, and only, a served health reply. The console log is not
// the gate: it is a printk stream, its readiness line is not a protocol, and it
// can appear before the listener binds (demo/agent-probe/main.go:54-73 — the
// demo's M1/M2). The health check is issued directly rather than through a
// generated stub because the transport takes service and method by name;
// "grpc.Health"/"Check" are the names the demo used.
//
// BOUNDED BY BOTH the budget and the caller's ctx, whichever comes first. A
// caller with a shorter deadline keeps its own bound, and its error —
// context.Canceled or context.DeadlineExceeded — is returned verbatim rather
// than the last dial failure: "the caller gave up" and "the guest refused" are
// different facts and must not print the same string.
//
// ON EXPIRY the error states the budget it waited, the number of attempts and
// the last underlying failure, so an operator can tell "the agent never came up"
// (budget exhausted, always refused) from "the agent came up late" (succeeded)
// without reproducing the run.
//
// It checks health and nothing else. It must NOT provision: creating the
// sandbox and its containers is Provision's job, and provisioning is not
// idempotent — a second sequence re-sends container creation the guest rejects
// for duplicate ids. Keeping the two verbs apart is what lets WaitReady retry.
func Wait(ctx context.Context, m ports.Machine, deps Deps) error {
	if ctx == nil {
		ctx = context.Background()
	}
	budget := deps.Budget
	if budget <= 0 {
		budget = DefaultWaitReadyBudget
	}
	clk := deps.Clock
	if clk == nil {
		clk = RealClock{}
	}

	start := time.Now()
	attempts := 0
	var lastErr error
	delay := WaitReadyInitialBackoff

	for {
		// The caller's ctx is checked BEFORE every attempt and before every
		// sleep, so a cancellation between two attempts cannot buy one more
		// dial or one more sleep.
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wait ready for machine %d: %w", m.Ref(), err)
		}

		attempts++
		err := attemptReady(ctx, m, deps.Dial)
		if err == nil {
			return nil
		}
		lastErr = err

		// A cancelled/expired context during the attempt is the caller's
		// bound, not a guest refusal: report it as such, immediately.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("wait ready for machine %d: %w", m.Ref(), ctxErr)
		}

		elapsed := clk.Since(start)
		if elapsed >= budget {
			return fmt.Errorf("wait ready for machine %d: agent did not answer within %v (%d attempts): %w",
				m.Ref(), elapsed, attempts, lastErr)
		}

		// Do not oversleep the budget: the last wait ends when it expires.
		if remaining := budget - elapsed; delay > remaining {
			delay = remaining
		}
		clk.Sleep(delay)

		// Grow to the cap. Doubling from 50ms reaches 250ms in three sleeps,
		// so a 10s budget costs a bounded number of dials rather than
		// hundreds.
		if delay < WaitReadyMaxBackoff {
			delay *= 2
			if delay > WaitReadyMaxBackoff {
				delay = WaitReadyMaxBackoff
			}
		}
	}
}

// attemptReady performs one complete readiness attempt: dial, handshake (inside
// NewVsock) and grpc.Health Check. The connection is closed here, on every path,
// so a retry loop cannot leak one socket per refusal.
func attemptReady(ctx context.Context, m ports.Machine, dial func(context.Context, ports.Machine) (*transport.Client, error)) error {
	c, err := dial(ctx, m)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()

	var resp agentgrpc.HealthCheckResponse
	return c.Call(ctx, "grpc.Health", "Check", &agentgrpc.CheckRequest{}, &resp)
}
