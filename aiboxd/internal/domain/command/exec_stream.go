package command

import (
	"context"

	"aiboxd/internal/domain/sandbox"
)

// ExecStreamer starts a command whose output is delivered incrementally.
//
// It is the streaming sibling of ExecAgent.Exec, not a replacement: Exec buffers
// both streams and returns them with the exit code, which is what a caller that
// only wants the final result needs. A caller that must forward output as it
// arrives — the HTTP layer's NDJSON command log — cannot use Exec, because a
// []byte is only available once the guest process has exited.
type ExecStreamer interface {
	// Start launches cmd on m and returns a handle to its streams.
	//
	// ctx bounds the LAUNCH only: the dial, the handshake and the ExecProcess
	// RPC. Cancelling it after Start has returned must NOT kill the guest
	// process and must not stop its output from being read. That separation is
	// deliberate and is the subtlest requirement of this port — see ExecStream's
	// doc for why. It means an implementation must not derive the lifetime of
	// its readers (or of the connection they use) from ctx.
	//
	// An error means the command never started. A command that starts and then
	// fails is not a Start error: it surfaces as Wait's exit code.
	Start(ctx context.Context, m sandbox.Machine, cmd Command) (ExecStream, error)
}

// ExecStream is one running command's output and exit code.
//
// The channels are the incremental part, and they carry two rules that a caller
// cannot see from their types:
//
//  1. A channel is CLOSED BY THE ADAPTER at end of stream, and by nobody else.
//     A consumer must not close it: it is receive-only, and closing it would
//     signal EOF to nobody while the adapter kept writing.
//  2. The two streams are read CONCURRENTLY by the adapter, so neither can starve
//     the other. A consumer that drains Stdout to completion before touching
//     Stderr still receives everything, but it stops applying backpressure to
//     Stderr while it reads Stdout, so it should select on both.
//
// The lifetime rules for the guest process are the important part:
//
//   - Cancelling a caller's context — for example because an HTTP client
//     disconnected — must not kill the guest process. The SDK recovers a
//     truncated log by asking for the logs again, and that only works if the
//     command kept running. Cancelling a READER is therefore not cancelling the
//     COMMAND: Start's ctx is spent before the handle exists, and Wait's ctx
//     bounds only the caller's patience, not the guest's life.
//   - Close detaches the caller from the stream. Like cancellation, it stops the
//     reader side; it must not send the guest a signal, a kill or a
//     DestroySandbox. The process runs to completion in the guest either way.
type ExecStream interface {
	// Stdout delivers the command's stdout in the order the guest produced it.
	// Chunks are byte slices in arrival order and need not align to lines; the
	// consumer reassembles. The channel is closed at end of stream and is never
	// nil, so ranging over it terminates.
	//
	// A chunk is at most one guest read (bounded by the adapter's read size), so
	// a command writing continuously cannot make one chunk unboundedly large.
	Stdout() <-chan []byte
	// Stderr is Stdout's counterpart for the command's stderr, with the same
	// chunking and the same close-at-end-of-stream rule. It is read concurrently
	// with Stdout, so a command that fills one stream cannot deadlock the other.
	Stderr() <-chan []byte
	// ContainerID and ExecID are the GUEST's keys for the process this stream
	// started. They exist so a later call can name the same process without the
	// stream: the stdin route answers a request that arrives while the command
	// is running, possibly after the stream that started it has been closed.
	//
	// They are immutable after Start returns, so reading them is safe from any
	// goroutine and after Close. They are NOT valid before Start: a zero value
	// means "this handle does not know", which a writer must refuse rather than
	// send to the guest (the agent's process map is keyed by exec id, and an
	// empty id names nothing).
	ContainerID() string
	ExecID() string
	// Wait blocks until the guest process exits and returns its exit code.
	//
	// It is a separate call because the exit code is not part of the output
	// stream: the HTTP layer emits it in a final record after the log records, so
	// it must be obtainable independently of when, or whether, the channels were
	// drained.
	//
	// An implementation whose wait DESTROYS the unread output must wait for its
	// own readers to reach EOF BEFORE it asks the guest for the code: on the
	// kata backend's agent, a wait that reaches the guest first removes the
	// process and every later read answers "process not found"
	// (internal/adapters/outbound/runtime/kata/guest/execstream/execstream.go:228, "Read first, then wait"). The kata
	// adapter therefore gates on its readers, and that is what lets a caller
	// call Wait concurrently with reading the channels and still receive all the
	// output. An implementation whose wait is independent of its output (the
	// in-memory fake, which closes its channels at the producer) does not need to
	// gate — but a caller must never assume it does: always drain both channels.
	//
	// A non-zero exit code is a RESULT, not an error — exactly as for
	// Agent.Exec: the value is the guest's exit code, not a raw wait status, and
	// must be passed through unchanged. An error means the exit code could not
	// be obtained, and it includes the case where a reader failed: a truncated
	// stream has no trustworthy code, so an implementation must report that
	// failure rather than a result.
	//
	// ctx bounds the WAIT, not the command: cancelling it makes Wait return its
	// error while the guest process keeps running. It bounds the wait for the
	// readers too, so a reader parked on a stalled stream cannot outlive the
	// caller's patience.
	Wait(ctx context.Context) (ExecResult, error)
	// Close releases the connection and stops the readers.
	//
	// It does NOT kill the guest process: no signal and no kill is sent, because
	// a detached reader is a caller that gave up, not a command that should die.
	// Output the guest produces after Close is discarded.
	//
	// It must be safe to call more than once, and safe to call while Wait is
	// blocked. Whichever of the two returns first wins the connection: if Wait
	// completed first, Close releases the connection afterwards and its error is
	// nil; if Close ran first, a blocked Wait returns a non-nil error rather than
	// hanging, and its exit code is not available. Callers that need the exit
	// code must therefore call Wait, not Close, to stop waiting.
	//
	// It returns an error only when the underlying connection refused to close.
	Close() error
}
