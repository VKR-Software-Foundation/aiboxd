package guest

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/guest/provision"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"fmt"
)

// Provision creates the guest side of one booted VM.
//
// It is NOT idempotent (command.Agent.Provision): the caller calls it once per
// machine, after WaitReady.
//
// A GuestSpec with no resolvers is REFUSED (CreateSandboxChecked), and the
// refusal is the LAST hop of the same rule the app applies before anything
// boots: a guest with an empty resolv.conf comes up Ready and then fails every
// name lookup with "bad address", which reads as a network fault. The payload
// builder owns the refusal so no adapter can send the DNS-less request.
func (a *Agent) Provision(ctx context.Context, m ports.Machine, spec ports.GuestSpec) error {
	if m == nil {
		return fmt.Errorf("provision: no machine")
	}
	return provision.Run(ctx, m, spec, provision.Deps{
		Verb: "provision",
		Ref:  m.Ref(),
		Dial: a.dial,
	})
}

// Resume provisions a FRESHLY BOOTED VM from a preserved writable disk.
//
// It sends the SAME sequence as Provision, on purpose: a filesystem-only resume
// boots a new VM, and the fresh guest agent's sandbox and container maps are
// empty. There is no in-guest state to "resume" — what was resumed is the disk
// (the VMM boots it as vdb), so the guest must be provisioned from scratch
// exactly as a create would.
//
// It is a distinct method rather than a flag on Provision because the CALLER's
// decision differs: create provisions a machine minted from an image, resume
// provisions one booted from a snapshot. The shared body is provision.Run, so
// the RPC order cannot drift between the two verbs.
//
// ALREADY-EXISTS IS NOT IGNORED. A fresh guest answers AlreadyExists only when it
// was NOT fresh — a retry against a live guest, or a VM that was never stopped.
// Reporting that as success would provision a container over a running one, which
// is the non-idempotency Provision documents; provisioning and resuming are both
// not idempotent and the caller owns calling each once (command.Agent).
func (a *Agent) Resume(ctx context.Context, m ports.Machine, spec ports.GuestSpec) error {
	if m == nil {
		return fmt.Errorf("resume: no machine")
	}
	return provision.Run(ctx, m, spec, provision.Deps{
		Verb: "resume",
		Ref:  m.Ref(),
		Dial: a.dial,
	})
}
