package ports

import (
	"context"

	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
)

// GuestSpec is what the guest is told about the sandbox it belongs to.
//
// It lives here rather than with the sandbox aggregate because the aggregate
// knows nothing about guests, containers or interfaces beyond the Attachment it
// already models. A GuestSpec is the port's translation of an aggregate into the
// identity an in-guest agent needs.
type GuestSpec struct {
	// SandboxID is the sandbox's id. It is the identity for the sandbox —
	// hashed in ids, carried in the API path — and never anything derived from
	// the machine that runs it: a machine ref is a host-side handle that
	// changes across boots, so a guest named after it would not survive a
	// migration and would not match what the client asked for.
	SandboxID string
	// Hostname is what the guest sets as its hostname. It is separate from
	// SandboxID so the two can diverge without a port change; the caller
	// currently passes the sandbox id.
	Hostname string
	// Network carries the MAC, IP and prefix the guest interface and its
	// default route are configured from. It is the attachment the VM was
	// actually booted with, so provisioning never re-derives an address.
	Network model.Attachment
	// ImageConfig is the config blob of the image this sandbox runs, as the
	// ArtifactStore read it during Materialize (Artifact.ImageConfig).
	//
	// It is here because an adapter that builds a container spec from an image
	// has to have the image: the guest never sees the OCI image, and a spec
	// built from a zero config runs the wrong argv, in the wrong directory, as
	// the wrong user. The uid-only User form is the case where it decides
	// whether the gid policy can act at all.
	//
	// The zero value means the store read no config, which is a legal image
	// (an image with no config blob); it is not a signal that a hop dropped it.
	ImageConfig image.ImageConfig
	// GIDPolicy is the policy ImageConfig.UserIDs uses for an image whose User
	// names only a uid, where the image config carries no group at all.
	//
	// It travels with the config rather than being read from a global or a
	// package default, for the same reason ImageConfig travels: the policy and
	// the config it acts on are one decision, and an adapter that received the
	// config but not the policy would resolve the gid from the zero value
	// (GIDRoot) while the operator asked for something else.
	GIDPolicy kernel.UserGroupPolicy
	// DNS is the resolver list the guest's /etc/resolv.conf is written from, as
	// bare IP addresses in fallback order.
	//
	// It is a deployment decision (aiboxd's -dns, AIBOXD_DNS, or what the
	// host's resolv.conf yielded) made ONCE at startup and carried to the guard
	// agent, never re-derived inside an adapter: an adapter that picked its own
	// resolver would decide, per sandbox, something the operator set once. The
	// old hardcoded 1.1.1.1 in the kata payload was exactly that.
	//
	// The addresses are already validated and are therefore passed through
	// verbatim. A loopback address CANNOT work: each sandbox has its own network
	// namespace, whose 127.0.0.0/8 is not the host's — 127.0.0.53 is
	// systemd-resolved's host stub and resolves nothing in the guest.
	//
	// An empty list is refused by the builders: it is a sandbox that looks Ready
	// and fails at the first name lookup.
	DNS []string
	// Resources is the sandbox's validated memory/vCPU envelope, carried so the
	// container payload's cgroup limits match the VM that actually booted. Nil
	// leaves the payload's own hardened defaults in place.
	Resources *model.Resources
	// Env is the sandbox's create-time environment, carried so the container
	// spec is built with it at boot.
	Env map[string]string
}

// GuestAgent is the in-guest control channel, minus command execution.
//
// Command execution (Exec) lives on command.ExecAgent, in the command slice
// (internal/domain/command/ports/agent.go): it is the command slice's port, not the
// lifecycle's. An adapter for this backend implements both, and the two
// interfaces are asserted separately where each is consumed.
type GuestAgent interface {
	// WaitReady blocks until the guest's agent is answering.
	//
	// It is a LIVENESS gate on the AGENT, and on nothing else: an adapter asks
	// the agent's own health service (grpc.Health.Check for the kata adapter)
	// whether it is serving. The marker it waits for is a served health reply,
	// never a line on the console.
	//
	// Console readiness belongs to the VM, not to the agent, and the two are
	// different facts: the kernel finishing boot says the VM is alive, while the
	// agent answering says there is a control channel to talk to. A console line
	// can appear before the listener binds, and it can appear on the VMM's
	// stderr instead of the configured serial file, so treating it as the gate
	// would both race the agent and depend on where the console happened to
	// land. Machine.ConsoleLogs() is the right input for observing VM boot;
	// this method is the right place to observe agent readiness, and it must not
	// scan for either a boot marker or a systemd readiness line.
	//
	// It must not create the sandbox, its containers or its network
	// configuration. Provision is the verb for that, and the two are separate
	// because provisioning is not idempotent. Keeping them apart is also what
	// lets WaitReady be called again (a retry, a probe) without creating
	// anything.
	WaitReady(ctx context.Context, m Machine) error
	// Provision creates the sandbox and its containers inside the running
	// guest.
	//
	// It must be called exactly once per machine, after WaitReady has
	// reported the agent healthy: a second call re-sends creation RPCs the
	// guest rejects for duplicate container ids, so provisioning is not
	// idempotent and the caller owns that discipline. It is separate from
	// WaitReady for that reason.
	//
	// Resume is the sibling for a machine booted from a preserved disk: the
	// same sequence, chosen by the resume path instead of the create path.
	Provision(ctx context.Context, m Machine, spec GuestSpec) error
	// Resume provisions a FRESHLY BOOTED VM from a preserved writable disk.
	//
	// It is a separate verb from Provision, not a flag on it, because the two are
	// chosen by different callers: create calls Provision for a machine minted
	// from an image, resume calls Resume for a machine booted from a snapshot.
	// Their guest-side work, though, is the SAME sequence — a filesystem-only
	// resume boots a new VM, and the fresh guest agent starts with an EMPTY
	// sandbox and container map. There is nothing to "resume" inside the guest:
	// Resume must run the same RPCs Provision does (CreateSandbox, the network,
	// the pause container, the real container), and it must fail if the guest
	// answers AlreadyExists, because that reply means the guest was NOT fresh.
	//
	// Like Provision it is NOT idempotent, and the caller owns calling it once,
	// after WaitReady.
	Resume(ctx context.Context, m Machine, spec GuestSpec) error
	// Sync flushes the guest's filesystem to the writable disk and returns once
	// the flush completed.
	//
	// It exists because stop is a VMM kill, not a guest shutdown: a page-cache
	// write the guest has not flushed is lost when the VMM dies, and a preserved
	// disk missing the last seconds of writes is a resume that silently rolls
	// back. The caller runs Sync BEFORE stopping a machine whose disk it intends
	// to Preserve.
	//
	// A failure — transport, or the guest's sync exiting non-zero — is an ERROR.
	// The caller has been told the disk is still dirty, and only it can decide
	// what that means for the snapshot it was about to take.
	//
	// ctx bounds the flush, and it must not kill or reset the VM: Sync is a
	// request to the guest, and a cancelled one leaves the guest to finish (or
	// not) on its own.
	Sync(ctx context.Context, m Machine) error
}
