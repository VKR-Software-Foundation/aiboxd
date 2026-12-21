package guest

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/guest/ready"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
)

// WaitReady blocks until the guest's agent answers, retrying until the budget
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
func (a *Agent) WaitReady(ctx context.Context, m ports.Machine) error {
	return ready.Wait(ctx, m, ready.Deps{
		Budget: a.WaitBudget,
		Dial:   a.dial,
		Clock:  a.clock,
	})
}
