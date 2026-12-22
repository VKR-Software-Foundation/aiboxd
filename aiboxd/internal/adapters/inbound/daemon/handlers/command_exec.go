package handlers

import (
	"context"
	"errors"
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
)

// handleCommand serves POST /v2/sandboxes/sessions/{sessionID}/cmd.
//
// It resolves the session, starts the command through the use case, records it,
// and then either streams it (waiting) or answers the metadata and leaves it
// running (detached).
//
// # One writer, and the flush
//
// Exactly one goroutine writes to w: this one. The stdout reader, the stderr
// reader and the waiter hand lines over a channel. Concurrent Write calls on one
// http.ResponseWriter are not safe, and even if they were, two writers could
// interleave a line's bytes and corrupt the NDJSON.
//
// Every line is FLUSHED. Without http.Flusher the whole body is buffered by
// net/http until the handler returns, so "streaming" would be a lie and the
// client would see nothing until the command exited — which is precisely what
// TestCommandStreamsStdoutBeforeTheCommandExits measures. The SDK starts its
// `finished` promise only after line 1 is read (api-client.js:256-258), so a
// buffered first line also delays the caller's progress reporting.
func (s *Deps) handleCommand(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
	if s.Run == nil {
		return httpx.Errorf(httpx.CodeNotImplemented, "POST %s is registered but no command runner is wired", r.URL.Path)
	}
	var req commandRequest
	if err := httpx.DecodeJSON(r.Body, &req); err != nil {
		return err
	}
	if req.Command == "" {
		return httpx.Errorf(httpx.CodeBadRequest, "command is required")
	}

	sb, sessionID, err := s.sessionForServing(p)
	if err != nil {
		return err
	}
	sandboxID := sb.ID()

	// cwd is required on the wire (validators.js:144) but optional in the
	// request (api-client.js:230-240 sends it only when the caller set one), so
	// an omitted cwd means the sandbox's own default — the same value the
	// session GET reports, which is where the SDK's `sandbox.cwd` reads it.
	cwd := req.Cwd
	if cwd == "" {
		cwd = DefaultCwd
	}

	cmd := command.Command{
		Path: req.Command,
		Args: req.Args,
		Env:  envList(req.Env),
		Dir:  cwd,
	}

	// The launch context is the request's: Start's ctx bounds the LAUNCH only
	// (internal/domain/command/ports/exec_stream.go:19-24), so this is the only lifetime guarantee it carries.
	stream, err := s.Run.RunCommand(r.Context(), sandboxID, cmd)
	if err != nil {
		return commandError(err, sessionID)
	}

	startedAt := views.NowMillis()
	cmdDTO := dto.CommandDTO{
		ID:        s.CommandIDs.NextID(),
		Name:      req.Command,
		Args:      nonNilArgs(req.Args),
		Cwd:       cwd,
		SessionID: sessionID,
		ExitCode:  nil,
		StartedAt: startedAt,
	}
	rec := s.Commands.Put(sandboxID, command.Meta{ID: cmdDTO.ID})
	s.Records.Put(rec, cmdDTO)

	// Bind the GUEST's keys to the record NOW, while the stream that started the
	// process is still in hand: the stdin route answers requests that arrive
	// after this handler has returned and called stream.Close, so the exec id
	// has to be captured here or not at all (command.ExecStream.ContainerID/ExecID).
	//
	// The MACHINE is the sandbox's ref, not the stream's: the domain stores the
	// opaque ref and sandbox.Machines maps it back to the handle, which is the
	// bridge the aggregate deliberately does not carry. A bind failure is a
	// wiring bug (an empty exec id) and it fails the request rather than being
	// ignored, because without it the stdin route would address a process the
	// guest does not have.
	if err := s.Commands.BindStdin(rec, stream.ExecID()); err != nil {
		apiErr := httpx.Errorf(httpx.CodeInternal, "record command %q: %v", cmdDTO.ID, err)
		rec.Fail(&command.Failure{Code: apiErr.Err.Code, Message: apiErr.Err.Message})
		_ = stream.Close()
		return apiErr
	}

	// Detached: answer the metadata as plain JSON and leave the command running.
	// The stream is handed to a background reader so the output is still recorded
	// for a later logs replay — that is the difference between "detached" and
	// "abandoned".
	if req.Wait == nil {
		s.detach(stream, rec)
		httpx.WriteJSON(w, http.StatusOK, dto.CommandResponse{Command: cmdDTO})
		return nil
	}

	return s.streamCommand(w, r, stream, rec)
}

// streamCommand writes the waiting form: metadata, log records, finish record.
func (s *Deps) streamCommand(w http.ResponseWriter, r *http.Request, stream command.ExecStream, rec *command.CommandRecord) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		// Not reachable through net/http (every ResponseWriter it hands out
		// implements Flusher) but reachable through a test recorder, and a
		// silently unflushed stream is worse than a loud failure.
		_ = stream.Close()
		return httpx.Errorf(httpx.CodeInternal, "response writer does not support flushing; the command stream cannot be delivered")
	}

	h := w.Header()
	h.Set("Content-Type", "application/x-ndjson")
	// No Content-Length: the body is written until the command exits. A
	// buffering proxy in front of this listener needs the header gone to stream
	// at all.
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if err := WriteNDJSON(w, flusher, dto.CommandResponse{Command: s.Records.DTOOf(rec)}); err != nil {
		s.detach(stream, rec)
		return nil
	}

	// lines carries everything the readers have for the single writer. A
	// capacity of one is deliberate: the readers block until the writer has taken
	// a line, which is the backpressure the port describes.
	//
	// The readers are NOT bound to the request context. A disconnect must stop
	// the WRITER, not the reading: the stream's channels are buffered and the
	// guest may already have produced output nobody has read yet, so cancelling
	// the readers there would discard exactly the bytes the logs replay exists to
	// serve (internal/domain/command/ports/exec_stream.go:46-51). They stop when the channel they feed
	// has no consumer left, which is what `detach` arranges.
	lines := make(chan lineRef, 1)
	go s.readStream(lines, "stdout", stream.Stdout())
	go s.readStream(lines, "stderr", stream.Stderr())

	// The exit code comes from a goroutine of its own so a blocked reader cannot
	// delay it, and it is UNCHANGED: command.ExecResult.ExitCode is the guest's
	// exit code, not a raw wait status (internal/domain/command/ports/exec_stream.go:98-100, and kata's
	// WaitProcessResponse.Status is p.exit_code). A >>8 here would turn 1 into 0.
	//
	// Wait runs CONCURRENTLY with the handler's Close and no lock is held across
	// it. That is deliberate, and the basis is the REAL adapter
	// (internal/adapters/outbound/runtime/kata/guest/execstream/execstream.go), not the fake:
	//
	//   - Wait itself does NOT race the output: it first waits for both readers
	//     to reach EOF, and only then issues WaitProcess
	//     (internal/adapters/outbound/runtime/kata/guest/execstream/execstream.go:228, "Read first, then wait"). That gate
	//     is what keeps this concurrent waiter from dropping the output of a
	//     fast command: kata-agent 4.4.0's do_wait_process removes the process
	//     from its map (rpc.rs:704,713), and a read after that answers "process
	//     not found" (rpc.rs:817-845).
	//   - Wait reads only s.conn, s.containerID and s.execID — all assigned in
	//     Start and never written again — plus the reader-error field behind its
	//     mutex, and calls s.conn.Call, on a transport.Client documented safe for
	//     concurrent use (kata/transport/transport.go:28-31).
	//   - Close writes s.closeErr inside closeOnce.Do and reads it after its own
	//     Do returns. Those two would race if Close ran twice at once — but this
	//     handler calls Close EXACTLY ONCE per stream: streamCommand closes on
	//     each mutually exclusive return branch, detachRest is only reached on
	//     branches that then return without the normal close, and the detached
	//     path (detach) never enters streamCommand. So Close never races Close
	//     here.
	//
	// A failed Wait is NOT a clean finish: `done` is closed on error, so the
	// record takes its terminal FAILED state and the body ends with the SDK's
	// in-band error record — {"stream":"error","data":{"code","message"}}
	// (validators.js:168-179, thrown as StreamError by api-client.js:274) —
	// instead of a finish record. A 0 there would report lost output as
	// success the client trusts (TestCommandDoesNotFinishWithExitZeroWhenTheStreamWasTruncated),
	// and leaving the record unfinished would answer the finish marker 409
	// forever (TestFinishMarkerAnswersTheFailureNot409).
	//
	// The port REQUIRES Close to be safe while Wait is blocked
	// (internal/domain/command/ports/exec_stream.go:116-121), and the adapter honours it by closing the
	// connection, which makes the in-flight Wait return. Serialising here would
	// be redundant — and it was removed only after this reading, never because
	// the fake happens to tolerate it.
	//
	// This is a READING of the adapter, not something a test can pin: the fake's
	// Close is sync.Once-idempotent and the overlap is timing-dependent, so
	// TestCommandWaitOverlapsCloseOnDisconnect runs the path under -race but does
	// not prove removability (see its doc). Only a reading of kata does.
	done := make(chan int, 1)
	go func() {
		res, err := stream.Wait(context.WithoutCancel(r.Context()))
		if err != nil {
			close(done)
			return
		}
		done <- int(res.ExitCode)
	}()

	// Two ways the stream ends: both readers hit EOF (open is 2) and the waiter
	// has a code, or the waiter's error ends it early.
	//
	// The exit code may arrive FIRST — the fake returns it at once, and a real
	// guest's exit is usually near the tail of its output — so the code is
	// remembered and the loop keeps going until both readers are done. Writing
	// the finish record before the readers have drained would put it ahead of
	// output the client is entitled to see and then end the body, which the SDK
	// treats as a truncated stream (api-client.js:267-277) and answers with a
	// logs replay that this response has made pointless.
	// The code is remembered in the loop and only recorded in the registry after
	// both readers are done (or by the tracked drain helper if the client leaves
	// early), so the finish marker cannot answer finished while buffered output
	// is still unappended. The finish record reads the code back from the record
	// (finishedDTO), which is also what the finish marker serves.
	haveCode := false
	code := 0
	failed := false
	open := 2
	for open > 0 {
		var l lineRef
		select {
		case <-r.Context().Done():
			// The client hung up. The output still has to be recorded, so the
			// remaining stream is handed to a tracked background drain and the
			// handler returns promptly instead of being pinned on a wedged
			// guest. A code already received is carried in the state.
			s.detachRest(drainState{stream: stream, lines: lines, open: open, done: done, haveCode: haveCode, code: code, failed: failed}, rec)
			return nil
		case c, ok := <-done:
			if !ok {
				return s.failCommand(w, flusher, rec, drainState{stream: stream, lines: lines, open: open, done: nil, haveCode: haveCode, code: code, failed: true})
			}
			// Remembered the moment it is known, not on the success path only:
			// the code is a property of the COMMAND, and a client that leaves
			// must not be able to take it with it.
			haveCode = true
			code = c
			// A nil channel never fires in a select, so clearing `done` is
			// what disables this arm once the code is known.
			done = nil
			continue
		case l = <-lines:
		}
		if l.chunk != nil {
			rec.AppendLog(l.stream, string(l.chunk))
			if err := WriteNDJSON(w, flusher, dto.LogDTO{Stream: l.stream, Data: string(l.chunk)}); err != nil {
				s.detachRest(drainState{stream: stream, lines: lines, open: open, done: done, haveCode: haveCode, code: code, failed: failed}, rec)
				return nil
			}
		}
		if l.eof {
			open--
		}
	}

	// Both readers are done, which is NOT the same as the code having arrived:
	// the fake (and a real fast exit) can close both channels before Wait's
	// result is taken, and the code then sits in `done` unclaimed. Collect it
	// here, after the loop rather than only inside it — and select on the
	// client's context too, so a disconnect while Wait is still pending returns
	// promptly and hands the pending Wait to the tracked drain.
	if !haveCode && !failed {
		select {
		case <-r.Context().Done():
			s.detachRest(drainState{stream: stream, lines: lines, open: open, done: done, haveCode: haveCode, code: code, failed: failed}, rec)
			return nil
		case c, ok := <-done:
			if !ok {
				// The readers are done; nothing unread is left on `lines`, so the
				// failure is recorded and answered here rather than drained.
				failed = true
				done = nil
			} else {
				haveCode = true
				code = c
				done = nil
			}
		}
	}

	return s.finishWaiting(w, flusher, rec, stream, failed, haveCode, code)
}

// commandLookup resolves the path parameters to a sandbox id, or returns the
// error the client should receive.
//
// It is sessionForServing: the strict parse, the epoch check and the state
// table, in one place, so the cmd-get, logs and stdin routes refuse exactly as
// the command route does. It used to be a prefix strip plus a bare existence
// check, which after resume would have resolved "sess_a_2" to the sandbox "a_2"
// — a different sandbox sharing a prefix — and served a command on a stopped one.
func (s *Deps) commandLookup(p httpx.Params) (sandboxID, sessionID string, err error) {
	sb, sessionID, err := s.sessionForServing(p)
	if err != nil {
		return "", sessionID, err
	}
	return sb.ID(), sessionID, nil
}

// commandError maps a use case error to the client-facing one.
//
// The state table's refusals are returned by the handler BEFORE the use case is
// reached (sessionForServing), so what lands here is a failure from the command
// itself or a race the use case caught. The stopped sentinel stays 410 — the
// resume signal — for the race: the sandbox went Stopped between the state check
// and Start.
func commandError(err error, sessionID string) error {
	switch {
	case errors.Is(err, sandbox.ErrSandboxStopped):
		// 410: the resume signal. withResume answers it by sending
		// GET ?resume=true, which now boots a new epoch.
		return httpx.Errorf(httpx.CodeSandboxStopped,
			"session %q: the sandbox is stopped; resume it (GET ?resume=true) or create a new one", sessionID)
	case errors.Is(err, sandbox.ErrSandboxNotFound):
		return httpx.Errorf(httpx.CodeSandboxNotFound, "session %q: sandbox not found", sessionID)
	case errors.Is(err, sandbox.ErrNotReady):
		return httpx.Errorf(httpx.CodeSandboxNotReady, "session %q: %v", sessionID, err)
	case errors.Is(err, sandbox.ErrMachineNotFound):
		// A Ready aggregate whose handle is gone: 409, the same answer the stop
		// route gives. A command that raced a stop is re-read by state in the use
		// case and arrives here as ErrSandboxStopped/Stopping/Snapshotting.
		return httpx.Errorf(httpx.CodeSandboxNotReady, "session %q: %v", sessionID, err)
	default:
		return httpx.Errorf(httpx.CodeInternal, "run command in session %q: %v", sessionID, err)
	}
}
