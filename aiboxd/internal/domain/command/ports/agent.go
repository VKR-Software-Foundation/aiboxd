package ports

import (
	"context"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// Command is one process to run in the guest.
type Command struct {
	Path string
	Args []string
	Env  []string
	Dir  string

	// UID and GID are the identity the process runs as, resolved from the
	// sandbox's image by the same call that builds the container's own init
	// process (image.ImageConfig.UserIDs, with the operator's GIDPolicy).
	//
	// They are RESOLVED ids rather than the image's raw User string because
	// the guest never sees the OCI image, and because resolution must happen
	// once: an adapter that re-parsed "1000" under a different policy would
	// exec the process as a different user than the container was created
	// with, which is the defect these fields fix. The use case resolves them
	// where it still holds the GuestSpec, and every adapter downstream just
	// carries the numbers.
	//
	// The zero value is 0:0 — root — which is both what an image with no USER
	// asks for and what a caller that does not resolve identity has always
	// got, so adding these fields changes no existing caller's behaviour.
	UID uint32
	GID uint32
}

// ExecResult is the outcome of one in-guest process.
type ExecResult struct {
	ExitCode kernel.ExitCode
	Stdout   []byte
	Stderr   []byte
}

// ExecAgent is the in-guest control channel's COMMAND half.
//
// It is separate from sandbox.GuestAgent, which carries the lifecycle verbs
// (WaitReady, Provision, Resume, Sync). The split is by slice, not by adapter: one
// adapter implements both, and each slice asserts only the interface it consumes.
// A caller that can exec must not thereby be able to provision a guest twice over.
type ExecAgent interface {
	// Exec runs one command and returns its result. A non-zero exit code is
	// a result, not an error; an error means the channel itself failed.
	Exec(ctx context.Context, m sandbox.Machine, cmd Command) (ExecResult, error)
}

// GuestAgent is the in-guest control channel, BOTH halves: the lifecycle verbs
// sandbox.GuestAgent declares and the Exec this package declares.
//
// It exists for the one caller that genuinely needs the whole channel — the
// composition root, which hands ONE adapter to both the lifecycle use cases and
// the fs/command routes. Every other caller names the half it consumes, so a verb
// cannot reach a capability its slice has no business with; naming this interface
// is the explicit statement that a site consumes both.
type GuestAgent interface {
	sandbox.GuestAgent
	ExecAgent
}

// StdinWriter feeds bytes to a running guest process, and closes its stdin.
//
// It is separate from ExecAgent and from ExecStreamer for the same reason those
// are separate from each other: the contract is different, and a caller that
// needs one should not be handed the other. It is also separate from ExecStream: a
// stream owns a connection and its readers, and tying stdin to it would mean
// holding a handle per command — which the command registry deliberately does
// not do (it is a record, not a resource).
//
// # THE GUEST IS NOT IDEMPOTENT, AND KEEPS NO POSITION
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
// ExecStream. An implementation must not send a signal, a kill or a
// DestroySandbox on error or on cancellation.
//
// execID is the guest key ContainerID/ExecID returned from the stream that
// started the process. An empty execID is a caller bug and must be refused
// rather than sent: the guest's process map is keyed by it, so an empty id
// addresses nothing (and kata treats one as invalid, agent.pb.go:371).
type StdinWriter interface {
	// WriteStdin sends data to the running exec execID on m and returns how
	// many bytes the guest accepted. It writes NOTHING when data is empty.
	WriteStdin(ctx context.Context, m sandbox.Machine, execID string, data []byte) (int, error)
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
	CloseStdin(ctx context.Context, m sandbox.Machine, execID string) error
}

// ProcessSignaller sends an EXPLICIT kill signal to one running guest process.
//
// It is a separate port from ExecStreamer and StdinWriter because it is the one
// verb that is allowed to kill: the no-signal rule on stream close, cancel and
// error stays exactly as it was, and nothing in those paths may call this.
//
// # EMPTY EXEC ID IS REFUSED BEFORE THE DIAL
//
// kata-agent's SignalProcessRequest carries ContainerId, ExecId and Signal, and
// an EMPTY ExecId means "every process in the container, including their
// descendants" (agent.pb.go:369-372). A caller that has not bound an exec id
// yet therefore must not reach the wire at all: an implementation refuses an
// empty execID with a non-nil error before dialling, so the refusal costs zero
// RPCs and can never signal the whole container by accident.
//
// ctx bounds THIS CALL only: a cancelled signal attempt does not kill anything
// else and does not alter the no-signal rule of the stream ports.
type ProcessSignaller interface {
	// Signal sends signal (a POSIX signal number, e.g. 9 or 15) to execID on m.
	Signal(ctx context.Context, m sandbox.Machine, execID string, signal int) error
}

// KillTarget is the command-record half the kill verb reads: the guest key the
// command was bound to and whether it already has a terminal outcome.
//
// It is an interface rather than the concrete record so the use case never
// imports the store (the layering is ports below store, never back).
type KillTarget interface {
	// StdinExecID is the guest key the command's process was bound to. It is
	// the same ContainerID/ExecID pair stdin writes address.
	StdinExecID() string
	// Finished reports whether the command already has a terminal outcome.
	Finished() bool
}
