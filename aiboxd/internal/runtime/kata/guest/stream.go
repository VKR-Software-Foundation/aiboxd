package guest

import (
	"aiboxd/internal/command"
	"aiboxd/internal/runtime/kata/payload"
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"aiboxd/internal/runtime/kata/transport"
	"aiboxd/internal/sandbox/ports"
	"context"
	"errors"
	"fmt"
	"sync"

	"google.golang.org/protobuf/types/known/emptypb"
)

var _ command.ExecStreamer = (*Agent)(nil)

// ErrStreamReadFailed reports that a read of the guest's output failed, so the
// stream is TRUNCATED: what the consumer saw is not everything the command wrote.
//
// It exists so a lost output cannot be mistaken for a clean end of stream. Wait
// returns it (joined with any other reader's failure) instead of an exit code,
// because an exit code over a short stream is a lie the HTTP layer would record
// as a finished command. Same rule as Agent.Exec, where a failed read is an
// error and not a result (agent_exec.go).
var ErrStreamReadFailed = errors.New("stream read failed")

// stream is one running guest command, as command.ExecStream.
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
type stream struct {
	conn *transport.Client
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

// setReadErr joins one reader failure into readErr. It joins EVERY failure
// rather than keeping only the first, so no reader's message is lost, but one is
// already enough for Wait to refuse an exit code.
func (s *stream) setReadErr(err error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	s.readErr = errorsJoin(s.readErr, err)
}

// ReadErr reports the failure that truncated this stream, or nil when both
// readers reached a clean EOF.
//
// It is final once both channels are closed: the readers publish their error
// before they signal Done, so a consumer that has drained both channels sees it.
// Wait is its only caller, and the error it reports to the caller is what carries
// the failure out; ReadErr is not part of command.ExecStream.
func (s *stream) ReadErr() error {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	return s.readErr
}

// Start launches cmd in the sandbox's container and returns its streams.
//
// It is Exec's streaming sibling and deliberately shares Exec's pieces: the same
// per-call dial, the same ExecProcess payload, the same container id, the same
// empty-response EOF rule (readStreamChunks) and the same untransformed exit code
// (waitProcessStatus). Only the delivery differs: chunks go to channels instead
// of into a buffer.
//
// ctx bounds the launch: the dial, the handshake and the ExecProcess RPC. It is
// spent once Start returns and never cancelled by the adapter afterwards, because
// a cancelled caller (an HTTP disconnect) must not kill a guest command the SDK
// will come back and re-read the logs of.
func (a *Agent) Start(ctx context.Context, m ports.Machine, cmd command.Command) (command.ExecStream, error) {
	c, err := a.dial(ctx, m)
	if err != nil {
		return nil, fmt.Errorf("start %q on machine %d: %w", cmd.Path, m.Ref(), err)
	}

	execID := fmt.Sprintf("exec-%d", a.nextExecSeq())
	req := payload.ExecProcess("", containerID, execID, cmd)
	if cmd.Dir != "" && req.GetProcess() != nil {
		req.Process.Cwd = cmd.Dir
	}

	var accepted emptypb.Empty
	if err := c.Call(ctx, agentService, "ExecProcess", req, &accepted); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("start %q on machine %d: %w", cmd.Path, m.Ref(), err)
	}

	// The readers live on a context of their own. Deriving them from ctx would
	// tie the stream's life to the request's, which is exactly what the port
	// forbids; Close is the only stop.
	readCtx, cancel := context.WithCancel(context.Background())
	s := &stream{
		conn:        c,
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
func (s *stream) read(ctx context.Context, ch chan<- []byte, method string) {
	defer s.readers.Done()
	err := readStreamChunks(ctx, s.conn, method, s.containerID, s.execID, func(chunk []byte) error {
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
func (s *stream) Stdout() <-chan []byte { return s.stdoutCh }

// Stderr implements command.ExecStream.
func (s *stream) Stderr() <-chan []byte { return s.stderrCh }

// ContainerID implements command.ExecStream. Both ids are written once in Start
// and never again, so these are safe to call from any goroutine and after
// Close — which is the point: the stdin route reads them while the stream is
// being closed by the handler that started it.
func (s *stream) ContainerID() string { return s.containerID }

// ExecID implements command.ExecStream: the guest-side key WriteStdin and
// CloseStdin address (agent.pb.go:1616-1618, 1836-1837).
func (s *stream) ExecID() string { return s.execID }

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
// The exit code passes through waitProcessStatus unchanged, for the reasons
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
func (s *stream) Wait(ctx context.Context) (command.ExecResult, error) {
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
	if err := s.conn.Call(ctx, agentService, "WaitProcess", &agentgrpc.WaitProcessRequest{
		ContainerId: s.containerID,
		ExecId:      s.execID,
	}, &waited); err != nil {
		return command.ExecResult{}, fmt.Errorf("stream wait: %w", err)
	}
	return command.ExecResult{
		// Untransformed: see waitProcessStatus.
		ExitCode: waitProcessStatus(waited.GetStatus()),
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
func (s *stream) Close() error {
	s.closeOnce.Do(func() {
		s.cancel()
		s.closeErr = s.conn.Close()
	})
	return s.closeErr
}
