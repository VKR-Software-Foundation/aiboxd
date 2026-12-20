package execstream

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/guest/readstream"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/adapters/outbound/runtime/kata/transport"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/shared/kernel"
	"context"
	"errors"
	"fmt"
	"sync"

	"google.golang.org/protobuf/types/known/emptypb"
)

// streamChunkBuffer is the capacity, in chunks, of each of an ExecStream's two
// channels.
//
// Buffered so the HTTP writer can be several flushes behind the guest without a
// read stalling: every stall is a stalled read, and a stalled read of one stream
// is time the guest pipes are not being drained.
//
// Bounded, and deliberately small, so a chatty command cannot allocate without
// limit while a slow consumer is not looking. The bound is in CHUNKS and each
// chunk is at most readChunkBytes, so the worst case per stream is
// streamChunkBuffer*readChunkBytes (16 KiB) whether the command writes one byte
// or a gigabyte.
//
// When the consumer is slower than the producer the reader BLOCKS on the send
// rather than growing a queue or dropping output: guest output cannot be
// reconstructed once discarded, so backpressure into the guest is the only
// correct answer. The cost is that a completely stopped consumer eventually stops
// the read, which is why Close exists.
const streamChunkBuffer = 4

// ErrStreamReadFailed reports that a read of the guest's output failed, so the
// stream is TRUNCATED: what the consumer saw is not everything the command wrote.
//
// It exists so a lost output cannot be mistaken for a clean end of stream. Wait
// returns it (joined with any other reader's failure) instead of an exit code,
// because an exit code over a short stream is a lie the HTTP layer would record
// as a finished command. Same rule as Agent.Exec, where a failed read is an
// error and not a result (agent_exec.go).
var ErrStreamReadFailed = errors.New("stream read failed")

// Stream is one running guest command, as command.ExecStream.
//
// Lifecycle, stated once because three goroutines share it:
//
//   - Start dials, sends ExecProcess and starts two readers. It owns the
//     connection and the readers' context.
//   - The readers call ReadStdout/ReadStderr until the FIRST empty response
//     (EOF), forwarding each chunk on the matching channel; each closes its
//     channel on the way out, so EOF is the channel closing. A read that FAILS
//     is remembered on the stream (readErr), so Wait can refuse to report an
//     exit code over a truncated stream.
//   - Wait waits for both readers to reach EOF, THEN issues WaitProcess on the
//     same connection and returns the exit code. The order is Exec's
//     (agent_exec.go) and it is not cosmetic: kata-agent 4.4.0's
//     do_wait_process (rpc.rs:704,713) removes the process from its map, and
//     do_read_stream (rpc.rs:817-845) then answers "process not found" — a Wait
//     first races the output and loses all of it.
//   - Close cancels the readers' context and closes the connection. The last of
//     Close and the readers to finish closes both channels, so they always close
//     exactly once and a consumer ranging over them never blocks forever.
//
// The readers' context is NOT the caller's. Start's ctx is spent on the launch,
// and Close is the only way to stop the readers — that is the detach rule
// (command.ExecStream) made concrete: a cancelled HTTP request cannot reach the
// guest process, but Close can stop the local readers.
type Stream struct {
	// Service is the ttrpc service name every call is addressed to.
	Service string
	conn    *transport.Client
	// cancel stops the readers. It is called by Close, and by a reader that
	// fails, so a dead stdout does not leave a stderr read parked forever.
	cancel context.CancelFunc

	// containerID and execID are the guest-side keys of the process THIS stream
	// started. They are kept so Wait names the same process Start launched
	// rather than re-deriving (or hardcoding) one.
	containerID string
	execID      string

	stdoutCh chan []byte
	stderrCh chan []byte

	// closeOnce guards the connection and the channel shutdown.
	closeOnce sync.Once
	// readers waits for both readers before the channels are closed.
	readers sync.WaitGroup
	// readersDone is closed by the last reader to exit.
	readersDone chan struct{}

	// readMu guards readErr, which a reader writes before its Done and Wait
	// reads after readersDone is closed. The mutex is what makes that read
	// race-free; -race is the guard on it.
	readMu  sync.Mutex
	readErr error

	closeErr error
}

// Start sends ExecProcess over conn and starts the two stream readers.
//
// It closes conn when ExecProcess fails and returns the raw error, so the
// caller owns the error wording for its own verb.
func Start(ctx context.Context, conn *transport.Client, service, containerID, execID string, req *agentgrpc.ExecProcessRequest) (*Stream, error) {
	var accepted emptypb.Empty
	if err := conn.Call(ctx, service, "ExecProcess", req, &accepted); err != nil {
		_ = conn.Close()
		return nil, err
	}

	// The readers live on a context of their own. Deriving them from ctx would
	// tie the stream's life to the request's, which is exactly what the port
	// forbids; Close is the only stop.
	readCtx, cancel := context.WithCancel(context.Background())
	s := &Stream{
		Service:     service,
		conn:        conn,
		cancel:      cancel,
		containerID: containerID,
		execID:      execID,
		stdoutCh:    make(chan []byte, streamChunkBuffer),
		stderrCh:    make(chan []byte, streamChunkBuffer),
		readersDone: make(chan struct{}),
	}

	s.readers.Add(2)
	go s.read(readCtx, s.stdoutCh, "ReadStdout")
	go s.read(readCtx, s.stderrCh, "ReadStderr")

	// One goroutine waits for both readers and closes the channels. Closing from
	// a reader would race the other one into a send on a closed channel; closing
	// after both have exited cannot.
	go func() {
		s.readers.Wait()
		close(s.readersDone)
		close(s.stdoutCh)
		close(s.stderrCh)
	}()

	return s, nil
}

// setReadErr joins one reader failure into readErr. It joins EVERY failure
// rather than keeping only the first, so no reader's message is lost, but one is
// already enough for Wait to refuse an exit code.
func (s *Stream) setReadErr(err error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	s.readErr = readstream.ErrorsJoin(s.readErr, err)
}

// ReadErr reports the failure that truncated this stream, or nil when both
// readers reached a clean EOF.
//
// It is final once both channels are closed: the readers publish their error
// before they signal Done, so a consumer that has drained both channels sees it.
// Wait is its only caller, and the error it reports to the caller is what carries
// the failure out; ReadErr is not part of command.ExecStream.
func (s *Stream) ReadErr() error {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	return s.readErr
}

// read forwards one guest stream to ch until EOF, Close, or a failure.
//
// It closes ch through the shared shutdown above, never itself; the deferred
// Done is what lets that shutdown know both streams are finished. A failure
// cancels the sibling reader too: leaving a read parked on a broken connection
// would keep the channels open for the rest of the VM's life.
//
// A failure is RECORDED, not swallowed: `s.cancel()` alone made a dead stream
// indistinguishable from a clean EOF, which is how lost output was reported as
// exit 0. The one case that is not a failure is Close cancelling a read that is
// still parked — the caller gave up, and a cancelled reader context says so.
func (s *Stream) read(ctx context.Context, ch chan<- []byte, method string) {
	defer s.readers.Done()
	err := readstream.ReadStreamChunks(ctx, s.conn, s.Service, method, s.containerID, s.execID, func(chunk []byte) error {
		// The guest's slice is copied out of the response before it is handed on:
		// the consumer may keep a chunk past this call, and the protobuf decoder
		// is free to reuse its buffers.
		out := make([]byte, len(chunk))
		copy(out, chunk)
		select {
		case ch <- out:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err == nil {
		return
	}
	if ctx.Err() != nil {
		// Close stopped us: the documented detach, not a lost stream.
		return
	}
	// Either a stream died or the connection did; in both cases the peer should
	// stop waiting, and Wait must not answer with an exit code.
	s.setReadErr(fmt.Errorf("%w: %w", ErrStreamReadFailed, err))
	s.cancel()
}

// Stdout implements command.ExecStream.
func (s *Stream) Stdout() <-chan []byte { return s.stdoutCh }

// Stderr implements command.ExecStream.
func (s *Stream) Stderr() <-chan []byte { return s.stderrCh }

// ContainerID implements command.ExecStream. Both ids are written once in Start
// and never again, so these are safe to call from any goroutine and after
// Close — which is the point: the stdin route reads them while the stream is
// being closed by the handler that started it.
func (s *Stream) ContainerID() string { return s.containerID }

// ExecID implements command.ExecStream: the guest-side key WriteStdin and
// CloseStdin address (agent.pb.go:1616-1618, 1836-1837).
func (s *Stream) ExecID() string { return s.execID }

// Wait returns the command's exit code, waiting for the output to be complete
// first.
//
// # Read first, then wait
//
// It waits for both readers to reach EOF, and only then issues WaitProcess. This
// is the non-streaming Exec's order (agent_exec.go) and it is
// required, not stylistic: kata-agent 4.4.0's do_wait_process (rpc.rs:704,713)
// REMOVES the process from the agent's map, and do_read_stream (rpc.rs:817-845)
// answers "process not found" to a read of a process that is gone. A Wait issued
// concurrently with the readers therefore races the output: on a fast command it
// wins, every read fails, and the caller gets exit 0 over an empty stream. (The
// guest's own SIGCHLD handler sets the exit state and closes the stream
// (signal.rs:95-101), so the readers DO reach EOF without WaitProcess.)
//
// The exit code passes through WaitProcessStatus unchanged, for the reasons
// documented there (rpc.rs:706, signal.rs:36-37): Status IS the exit code, and a
// >>8 would report every failure as success.
//
// Waiting is a separate call from reading because the code is not part of the
// stream: the HTTP layer emits it last.
//
// It does not read the channels, so it is safe to call while a consumer ranges
// over them.
//
// # Errors
//
// A reader failure is an ERROR here, never a clean exit: the stream is truncated
// and the exit code is not trustworthy, so Wait returns ErrStreamReadFailed
// (joined with the read's own error) instead of a result. That is Exec's rule
// too — it errors out rather than returning partial output as a success.
//
// ctx bounds the WAIT only, and it bounds BOTH halves of it: cancelling it
// returns promptly even while a reader is still blocked, without reaching the
// guest process. Close is what stops the readers.
//
// If Close already ran, Wait returns the connection's error rather than an exit
// code: Close wins, as command.ExecStream documents.
func (s *Stream) Wait(ctx context.Context) (command.ExecResult, error) {
	// The readers gate. Done means both reached EOF (or Close cancelled them) —
	// never "WaitProcess may run anyway" — so WaitProcess cannot remove the
	// process out from under a read.
	select {
	case <-s.readersDone:
	case <-ctx.Done():
		return command.ExecResult{}, fmt.Errorf("stream wait: %w", ctx.Err())
	}
	if err := s.ReadErr(); err != nil {
		// The output is incomplete; an exit code over it would be a lie.
		return command.ExecResult{}, err
	}

	var waited agentgrpc.WaitProcessResponse
	// The container and exec ids are re-derived from the request that started
	// this stream, so they are carried on the stream rather than guessed here.
	if err := s.conn.Call(ctx, s.Service, "WaitProcess", &agentgrpc.WaitProcessRequest{
		ContainerId: s.containerID,
		ExecId:      s.execID,
	}, &waited); err != nil {
		return command.ExecResult{}, fmt.Errorf("stream wait: %w", err)
	}
	return command.ExecResult{
		// Untransformed: see WaitProcessStatus.
		ExitCode: WaitProcessStatus(waited.GetStatus()),
	}, nil
}

// Close stops the readers and releases the connection. It does not kill the
// guest process: no signal and no kill is sent, which is the whole of the detach
// rule.
//
// It is idempotent: the first call does the work, later calls return the same
// result without repeating it. It is safe while Wait is blocked — closing the
// connection makes the in-flight Wait return an error, so Close is what wins
// that race (see command.ExecStream.Close). It is also safe to call CONCURRENTLY:
// the write to s.closeErr happens inside the Once closure and every read
// happens after the caller's own Do returns, and sync.Once guarantees "the
// return from f synchronizes before the return from any call of once.Do(f)"
// (sync/once.go:15-17). So the winner's write is published to every loser's
// read, and no caller can observe a partially-published value.
//
// The field exists rather than a local because a LOSER must also get the
// winner's result: a local captured in the closure is visible only to the
// goroutine that ran it, so losers would return their own zero value.
//
// The channels are NOT closed here: the readers close them once they observe the
// cancelled context, so a consumer reading concurrently never sees a closed
// channel while a reader might still send on it.
func (s *Stream) Close() error {
	s.closeOnce.Do(func() {
		s.cancel()
		s.closeErr = s.conn.Close()
	})
	return s.closeErr
}

// WaitProcessStatus converts WaitProcessResponse.Status to a domain exit code.
//
// It is the identity on purpose, and it must stay that way.
//
// kata-containers 4.4.0 src/agent/src/rpc.rs:706 sets
//
//	resp.status = p.exit_code
//
// and src/agent/src/signal.rs:36-37 fills p.exit_code from
// WaitStatus::Exited(_, code) => code and WaitStatus::Signaled(_, sig, _) =>
// 128 + sig. The wire value is therefore the exit code itself: exit 1 arrives as
// 1, and a SIGKILL death as 137.
//
// A `>>8` (the classic decode of a RAW wait status word) turns 1 into 0 and 137
// into 0 — every failure would be reported as success. There is no
// "256 problem" to fix, and no masking of any kind happens here. The test
// TestAgentExitStatusIsTheExitCodeNotARawWaitStatus exists to catch exactly that
// edit.
func WaitProcessStatus(status int32) kernel.ExitCode {
	return kernel.ExitCode(status)
}

var _ command.ExecStream = (*Stream)(nil)
