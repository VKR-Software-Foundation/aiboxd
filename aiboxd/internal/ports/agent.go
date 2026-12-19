package ports

import (
	"context"

	"aiboxd/internal/domain"
)

// Command is one process to run in the guest.
type Command struct {
	Path string
	Args []string
	Env  []string
	Dir  string

	// UID and GID are the identity the process runs as, resolved from the
	// sandbox's image by the same domain call that builds the container's own
	// init process (domain.ImageConfig.UserIDs, with the operator's GIDPolicy).
	//
	// They are RESOLVED ids rather than the image's raw User string because
	// the guest never sees the OCI image, and because resolution must happen
	// once: an adapter that re-parsed "1000" under a different policy would
	// exec the process as a different user than the container was created
	// with, which is the defect these fields fix. The app resolves them where
	// it still holds the GuestSpec, and every adapter downstream just carries
	// the numbers.
	//
	// The zero value is 0:0 — root — which is both what an image with no USER
	// asks for and what a caller that does not resolve identity has always
	// got, so adding these fields changes no existing caller's behaviour.
	UID uint32
	GID uint32
}

// ExecResult is the outcome of one in-guest process.
type ExecResult struct {
	ExitCode domain.ExitCode
	Stdout   []byte
	Stderr   []byte
}

// GuestSpec is what the guest is told about the sandbox it belongs to.
//
// It lives here rather than in domain because the domain is the sandbox
// aggregate and knows nothing about guests, containers or interfaces beyond the
// Attachment it already models. A GuestSpec is the port's translation of an
// aggregate into the identity an in-guest agent needs.
type GuestSpec struct {
	// SandboxID is the domain sandbox's id. It is the app's identity for the
	// sandbox — hashed in ids, carried in the API path — and never anything
	// derived from the machine that runs it: a machine ref is a host-side
	// handle that changes across boots, so a guest named after it would not
	// survive a migration and would not match what the client asked for.
	SandboxID string
	// Hostname is what the guest sets as its hostname. It is separate from
	// SandboxID so the two can diverge without a port change; the app
	// currently passes the sandbox id.
	Hostname string
	// Network carries the MAC, IP and prefix the guest interface and its
	// default route are configured from. It is the attachment the VM was
	// actually booted with, so provisioning never re-derives an address.
	Network domain.Attachment
	// ImageConfig is the config blob of the image this sandbox runs, as the
	// ArtifactStore read it during Materialize (ports.Artifact.ImageConfig).
	//
	// It is here because an adapter that builds a container spec from an image
	// has to have the image: the guest never sees the OCI image, and a spec
	// built from a zero config runs the wrong argv, in the wrong directory, as
	// the wrong user. The uid-only User form is the case where it decides
	// whether the gid policy can act at all.
	//
	// The zero value means the store read no config, which is a legal image
	// (an image with no config blob); it is not a signal that a hop dropped it.
	ImageConfig domain.ImageConfig
	// GIDPolicy is the policy ImageConfig.UserIDs uses for an image whose User
	// names only a uid, where the image config carries no group at all.
	//
	// It travels with the config rather than being read from a global or a
	// package default, for the same reason ImageConfig travels: the policy and
	// the config it acts on are one decision, and an adapter that received the
	// config but not the policy would resolve the gid from the zero value
	// (GIDRoot) while the operator asked for something else.
	GIDPolicy domain.UserGroupPolicy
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
}

// Agent is the in-guest control channel.
type Agent interface {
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
	// Exec runs one command and returns its result. A non-zero exit code is
	// a result, not an error; an error means the channel itself failed.
	Exec(ctx context.Context, m Machine, cmd Command) (ExecResult, error)
}

// GuestFile is one file or directory to CREATE in the guest.
//
// It is an entry of a write operation, not a path on a host: Path is the
// ABSOLUTE destination inside the guest, already resolved by the caller. The
// port does not join a base directory or sanitise anything — deciding what a
// relative name means is the caller's job, and doing it here as well would give
// two places an opinion about it.
//
// Dir distinguishes a directory from a file. A directory carries no Content; its
// Mode is applied to the directory itself, so `0755` is a directory that is
// traversable and not writable by others, not a file with mode 0755 minus the
// type bits.
type GuestFile struct {
	Path    string
	Mode    uint32
	Uid     int32
	Gid     int32
	Dir     bool
	Content []byte
}

// StdinWriter feeds bytes to a running guest process, and closes its stdin.
//
// It is separate from Agent and from FileWriter for the same reason those are
// separate from each other: the contract is different, and a caller that needs
// one should not be handed the other. It is also separate from ExecStream: a
// stream owns a connection and its readers, and tying stdin to it would mean
// holding a handle per command — which the command registry deliberately does
// not do (it is a record, not a resource).
//
// # THE GUEST IS NOT IDEMPOTENT, AND KEEPS NO POSITION
//
// kata-agent's WriteStreamRequest is {ContainerId, ExecId, Data} and nothing
// else (agent.pb.go:1611-1619). There is no offset, no sequence number and no
// dedupe: the bytes go into the process's stdin pipe as they arrive
// (rpc.rs:739-761). A resend therefore writes the bytes TWICE, and the guest
// cannot tell.
//
// OFFSET ACCOUNTING BELONGS TO THE CALLER. A client that knows its position
// (the SDK sends `offset`, api-client.js:458-462) relies on the server having
// skipped what it already delivered, so whoever implements that skip must sit
// above this port, where the ledger lives. Nothing here re-reads, rewinds or
// buffers: this is the pipe.
//
// # BYTES ACCEPTED, NOT BYTES SENT
//
// WriteStdin returns the bytes the GUEST accepted BY THIS CALL
// (WriteStreamResponse.Len, agent.pb.go:1674-1680). A short return is legal — a
// pipe has a capacity and the guest may take less — and it is not an error. The
// caller must not treat the return as the total: adding it to a running total is
// the caller's job, and reporting the request length instead is a lie about
// bytes the guest never saw.
//
// A non-nil error means the channel failed. Some bytes may still have been
// accepted before it did, and the count returned alongside the error is what the
// caller may rely on.
//
// # LIFETIMES
//
// ctx bounds THIS CALL only — one dial and one RPC. It is not the process's
// lifetime: a cancelled stdin write must not kill a guest command, exactly as for
// ExecStream (ports/exec_stream.go:40-51). An implementation must not send a
// signal, a kill or a DestroySandbox on error or on cancellation.
//
// execID is the guest key ContainerID/ExecID returned from the stream that
// started the process. An empty execID is a caller bug and must be refused
// rather than sent: the guest's process map is keyed by it, so an empty id
// addresses nothing (and kata treats one as invalid, agent.pb.go:371).
type StdinWriter interface {
	// WriteStdin sends data to the running exec execID on m and returns how
	// many bytes the guest accepted. It writes NOTHING when data is empty.
	WriteStdin(ctx context.Context, m Machine, execID string, data []byte) (int, error)
	// CloseStdin closes execID's stdin, so the process reads EOF once it has
	// consumed what is pending.
	//
	// It is a separate RPC (CloseStdinRequest, agent.pb.go:1831-1838), not
	// "WriteStdin with nothing": an empty write sends no data and closes
	// nothing.
	//
	// It is NOT idempotent at the guest and must not be assumed to be: a second
	// close on a process whose stdin is already closed is the guest's answer to
	// give. The wire route is idempotent instead, by not calling this twice
	// (see the command_stdin_unavailable handling).
	CloseStdin(ctx context.Context, m Machine, execID string) error
}
