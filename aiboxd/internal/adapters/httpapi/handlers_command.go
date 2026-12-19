package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"sync"

	"aiboxd/internal/app"
	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// The command route and its two recovery endpoints.
//
// Everything here is derived from the pinned SDK, not from taste:
//
//   - The request body is api-client.js:230-240 (waiting) and :302-310
//     (detached), i.e. capture.jsonl:3 and :5. wait is what selects the media
//     type: its PRESENCE means the client will read NDJSON.
//   - The waiting response is metadata record, zero or more {stream,data}
//     records, one finish record — in that order, because the SDK reads line 1
//     as CommandResponse (api-client.js:256-258) and rejects a null exit code
//     there, and reads the finished record FIRST as a `command` key then falls
//     back to LogLine.parse (api-client.js:272-273).
//   - The detached response is plain JSON: answering NDJSON to it produces
//     "Unexpected non-whitespace character after JSON" (FINDINGS.md §4).
//   - Recovery is GET .../logs then GET .../cmd/{id}?wait=true
//     (api-client.js:278-290), which is why the registry exists at all.

// commandRequest is the POST .../cmd body.
//
// Every field the SDK can send (api-client.js:230-240) is modelled, because
// decodeJSON rejects unknown fields: a field we omitted would turn every command
// into a 400, which is the alarm working as intended.
type commandRequest struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Cwd     string            `json:"cwd"`
	Env     map[string]string `json:"env"`
	Sudo    *bool             `json:"sudo"`
	// Wait is a *bool so "wait was sent" is distinguishable from "wait:false":
	// it is the presence of the key, not its value, that selects the NDJSON
	// form, because the SDK sends wait:true literally.
	Wait *bool `json:"wait"`
	// Logs is modelled and does not change the response: the SDK sends it to
	// request recovery (`if (params.logs) ... getLogsStream`, api-client.js:280).
	// Recovery works for every command here, so the field is accepted and noted
	// rather than acted on.
	Logs        *bool `json:"logs"`
	AttachStdin *bool `json:"attachStdin"`
	Timeout     int64 `json:"timeout"`
}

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
func (s *Server) handleCommand(w http.ResponseWriter, r *http.Request, p Params) error {
	if s.run == nil {
		return errorf(CodeNotImplemented, "POST %s is registered but no command runner is wired", r.URL.Path)
	}
	var req commandRequest
	if err := decodeJSON(r.Body, &req); err != nil {
		return err
	}
	if req.Command == "" {
		return errorf(CodeBadRequest, "command is required")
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
		cwd = defaultCwd
	}

	cmd := ports.Command{
		Path: req.Command,
		Args: req.Args,
		Env:  envList(req.Env),
		Dir:  cwd,
	}

	// The launch context is the request's: Start's ctx bounds the LAUNCH only
	// (ports/exec_stream.go), so this is the only lifetime guarantee it carries.
	stream, err := s.run.RunCommand(r.Context(), sandboxID, cmd)
	if err != nil {
		return commandError(err, sessionID)
	}

	startedAt := nowMillis()
	dto := CommandDTO{
		ID:        s.commandIDs.nextID(),
		Name:      req.Command,
		Args:      nonNilArgs(req.Args),
		Cwd:       cwd,
		SessionID: sessionID,
		ExitCode:  nil,
		StartedAt: startedAt,
	}
	rec := s.commands.put(sandboxID, dto)

	// Bind the GUEST's keys to the record NOW, while the stream that started the
	// process is still in hand: the stdin route answers requests that arrive
	// after this handler has returned and called stream.Close, so the exec id
	// has to be captured here or not at all (ports.ExecStream.ContainerID/ExecID).
	//
	// The MACHINE is the sandbox's ref, not the stream's: the domain stores the
	// opaque ref and app.Machines maps it back to the handle, which is the
	// bridge the aggregate deliberately does not carry. A bind failure is a
	// wiring bug (an empty exec id) and it fails the request rather than being
	// ignored, because without it the stdin route would address a process the
	// guest does not have.
	if err := s.commands.bindStdin(rec, stream.ExecID()); err != nil {
		_ = stream.Close()
		return errorf(CodeInternal, "record command %q: %v", dto.ID, err)
	}

	// Detached: answer the metadata as plain JSON and leave the command running.
	// The stream is handed to a background reader so the output is still recorded
	// for a later logs replay — that is the difference between "detached" and
	// "abandoned".
	if req.Wait == nil {
		s.detach(stream, rec)
		writeJSON(w, http.StatusOK, CommandResponse{Command: dto})
		return nil
	}

	return s.streamCommand(w, r, stream, rec)
}

// streamCommand writes the waiting form: metadata, log records, finish record.
func (s *Server) streamCommand(w http.ResponseWriter, r *http.Request, stream ports.ExecStream, rec *commandRecord) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		// Not reachable through net/http (every ResponseWriter it hands out
		// implements Flusher) but reachable through a test recorder, and a
		// silently unflushed stream is worse than a loud failure.
		_ = stream.Close()
		return errorf(CodeInternal, "response writer does not support flushing; the command stream cannot be delivered")
	}

	h := w.Header()
	h.Set("Content-Type", "application/x-ndjson")
	// No Content-Length: the body is written until the command exits. A
	// buffering proxy in front of this listener needs the header gone to stream
	// at all.
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if err := writeNDJSON(w, flusher, CommandResponse{Command: rec.dto}); err != nil {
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
	// serve (ports/exec_stream.go:48-51). They stop when the channel they feed
	// has no consumer left, which is what `detach` arranges.
	lines := make(chan lineRef, 1)
	go s.readStream(lines, "stdout", stream.Stdout())
	go s.readStream(lines, "stderr", stream.Stderr())

	// The exit code comes from a goroutine of its own so a blocked reader cannot
	// delay it, and it is UNCHANGED: ports.ExecResult.ExitCode is the guest's
	// exit code, not a raw wait status (ports/exec_stream.go, and kata's
	// WaitProcessResponse.Status is p.exit_code). A >>8 here would turn 1 into 0.
	//
	// Wait runs CONCURRENTLY with the handler's Close and no lock is held across
	// it. That is deliberate, and the basis is the REAL adapter
	// (internal/adapters/kata/stream.go), not the fake:
	//
	//   - Wait itself does NOT race the output: it first waits for both readers
	//     to reach EOF, and only then issues WaitProcess
	//     (internal/adapters/kata/stream.go, "Read first, then wait"). That gate
	//     is what keeps this concurrent waiter from dropping the output of a
	//     fast command: kata-agent 4.4.0's do_wait_process removes the process
	//     from its map (rpc.rs:704,713), and a read after that answers "process
	//     not found" (rpc.rs:817-845).
	//   - Wait reads only s.conn, s.containerID and s.execID — all assigned in
	//     Start and never written again — plus the reader-error field behind its
	//     mutex, and calls s.conn.Call, on a transport.Client documented safe for
	//     concurrent use (transport.go:28-31).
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
	// (ports/exec_stream.go:85-88), and the adapter honours it by closing the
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
	// The code is recorded in the registry as soon as it arrives, so the loop
	// only tracks how many readers are left. The finish record reads the code
	// back from the record (finishedDTO), which is also what the finish marker
	// serves.
	haveCode := false
	open := 2
	for open > 0 {
		var l lineRef
		select {
		case <-r.Context().Done():
			// The client hung up. The output still has to be recorded, so the
			// loop does not get to stop: the records are read off the same
			// channel and written to the registry instead of the socket. A
			// code already received is already recorded, so nothing is lost by
			// leaving now.
			s.detachRest(stream, rec, lines, &open, done)
			return nil
		case c, ok := <-done:
			if !ok {
				return s.failCommand(w, flusher, stream, rec, lines, &open, nil)
			}
			// Recorded the moment it is known, not on the success path only:
			// the code is a property of the COMMAND, and a client that leaves
			// must not be able to take it with it.
			rec.finish(c)
			haveCode = true
			// A nil channel never fires in a select, so clearing `done` is
			// what disables this arm once the code is known.
			done = nil
			continue
		case l = <-lines:
		}
		if l.chunk != nil {
			rec.appendLog(l.stream, string(l.chunk))
			if err := writeNDJSON(w, flusher, logDTO{Stream: l.stream, Data: string(l.chunk)}); err != nil {
				pending := done
				if haveCode {
					// Already consumed: handing the drained channel to
					// detachRest would block it forever.
					pending = nil
				}
				s.detachRest(stream, rec, lines, &open, pending)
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
	// here, after the loop rather than only inside it.
	if !haveCode {
		c, ok := <-done
		if !ok {
			// The readers are done; nothing unread is left on `lines`, so the
			// failure is recorded and answered here rather than drained.
			s.failRecord(rec)
			if err := writeNDJSON(w, flusher, errorRecord(rec.failure())); err != nil {
				_ = stream.Close()
				return nil
			}
			_ = stream.Close()
			return nil
		}
		rec.finish(c)
		haveCode = true
	}

	// Every path above leaves the code recorded in the registry.
	// The finish record is the LAST write, and its exit code is the guest's,
	// unmasked (validators.js:150 requires a number here).
	if err := writeNDJSON(w, flusher, CommandResponse{Command: finishedDTO(rec)}); err != nil {
		_ = stream.Close()
		return nil
	}
	return stream.Close()
}

// detachRest takes over a stream whose client has gone: it keeps reading the SAME
// channel (one consumer per channel, always) and records what arrives, so the
// logs replay and the finish marker are complete. It returns when both streams
// have ended.
//
// It is the disconnect path and the failed-Wait path. Neither kills the command:
// ports/exec_stream.go — "Cancelling a caller's context — for example because an
// HTTP client disconnected — must not kill the guest process."
func (s *Server) detachRest(stream ports.ExecStream, rec *commandRecord, lines <-chan lineRef, open *int, done chan int) {
	// `done` is nil when the caller already has the code (the select consumed
	// it). Receiving from a nil channel blocks forever, so every send below is
	// guarded by exactly that: "nobody has the code yet".
	waiting := done != nil
	for *open > 0 {
		l := <-lines
		if l.chunk != nil {
			rec.appendLog(l.stream, string(l.chunk))
		}
		if l.eof {
			*open--
		}
		// A code that arrives mid-drain must be recorded as soon as it is
		// available; without this probe every disconnect would wait for both
		// readers before the finish marker could answer.
		//
		// A CLOSED `done` is a failed Wait, not "no code yet": the record takes
		// its terminal FAILED state here too. This is the disconnect and
		// write-failure path, and leaving it unfinished is the same 409-forever
		// hang the waiting form's failure handling removes — the marker would
		// answer "not finished" for a command whose failure is already known.
		if waiting {
			select {
			case c, ok := <-done:
				waiting = false
				if ok {
					rec.finish(c)
				} else {
					s.failRecord(rec)
				}
			default:
			}
		}
	}
	// Both readers are done. Wait may still be outstanding — it is its own
	// goroutine and can lose the race against a fast pump — so the code is
	// collected here rather than only during the drain. A failed Wait closes
	// `done` instead of sending: the record then takes its terminal FAILED
	// state, so the finish marker answers why there is no code instead of 409
	// forever.
	if waiting {
		if c, ok := <-done; ok {
			rec.finish(c)
		} else {
			s.failRecord(rec)
		}
	}
	_ = stream.Close()
}

// failRecord gives rec its terminal failed state: the exit code could not be
// obtained.
//
// It is the ONE description of that outcome, so the NDJSON body, the finish
// marker and every recovery path say the same thing about the same command.
func (s *Server) failRecord(rec *commandRecord) *APIError {
	apiErr := errorf(CodeInternal, "command %q: the exit code could not be obtained", rec.dto.ID)
	rec.fail(apiErr)
	return apiErr
}

// failCommand is the waiting form's failed-Wait branch: no exit code will ever
// arrive, so the command gets its terminal failure, the rest of the output is
// drained into the record (never killed — the readers still own the stream), the
// failure is written as the body's LAST record, and the handler returns nil so
// the dispatcher does not append a second response.
//
// Nil rather than the error is deliberate: the status line was already 200 before
// the first record, so returning the error would have the router write a second
// envelope after this one — the duplicate that made the failure unreadable in the
// first place. A failed write means the client is gone, which is not an error to
// report on a body that no longer has a reader.
func (s *Server) failCommand(w http.ResponseWriter, flusher http.Flusher, stream ports.ExecStream, rec *commandRecord, lines <-chan lineRef, open *int, done chan int) error {
	apiErr := s.failRecord(rec)
	s.detachRest(stream, rec, lines, open, done)
	_ = writeNDJSON(w, flusher, errorRecord(apiErr))
	return nil
}

// lineRef is one message from a reader to the single writer: a chunk, an
// end-of-stream marker, or both (the final chunk of a stream that then closes).
type lineRef struct {
	stream string
	chunk  []byte
	eof    bool
}

// readStream forwards one channel to the reader loop, marking EOF explicitly so
// the loop can count a closed channel without also counting a nil chunk as
// output.
//
// It has no context of its own on purpose: it stops when `chunks` closes. That is
// the only correct stop signal, because cancelling it could drop output the guest
// has already produced and that the logs replay must be able to serve
// (ports/exec_stream.go:48-51).
func (s *Server) readStream(out chan<- lineRef, name string, chunks <-chan []byte) {
	for {
		chunk, ok := <-chunks
		if !ok {
			out <- lineRef{stream: name, eof: true}
			return
		}
		if len(chunk) == 0 {
			continue
		}
		out <- lineRef{stream: name, chunk: chunk}
	}
}

// detach is the DETACHED form's consumer. A detached command has no writer at
// all, so it needs its own readers; the waiting form never calls this, because
// there the handler's readers are already draining the channel and
// detachRest continues them.
//
// It takes the exit code from Wait, not from Close, because Close wins the
// connection and makes a blocked Wait return an error — and a record without an
// exit code cannot answer the finish marker. It closes the stream only after the
// readers are done: Close discards whatever the guest produces afterwards
// (ports/exec_stream.go:83).
func (s *Server) detach(stream ports.ExecStream, rec *commandRecord) {
	go func() {
		lines := make(chan lineRef, 1)
		go s.readStream(lines, "stdout", stream.Stdout())
		go s.readStream(lines, "stderr", stream.Stderr())

		open := 2
		go func() {
			res, err := stream.Wait(context.Background())
			if err == nil {
				rec.finish(int(res.ExitCode))
			} else {
				// No reader of this body will ever be told: the command was
				// answered before it ran. The failure still has to be the
				// record's outcome, or the finish marker answers 409 forever.
				s.failRecord(rec)
			}
			for open > 0 {
				l := <-lines
				if l.chunk != nil {
					rec.appendLog(l.stream, string(l.chunk))
				}
				if l.eof {
					open--
				}
			}
			_ = stream.Close()
		}()
	}()
}

// handleCommandGet serves GET .../cmd/{cmdID}?wait=true: the finish marker.
//
// The SDK reads it with CommandFinishedResponse when wait=true and
// CommandResponse otherwise (api-client.js:329), so both forms carry exitCode;
// with wait=true it must be a NUMBER, and a command that has not finished yet is
// a 409 rather than a null, because a null is exactly what the SDK's validator
// rejects at that path.
func (s *Server) handleCommandGet(w http.ResponseWriter, r *http.Request, p Params) error {
	sandboxID, sessionID, err := s.commandLookup(p)
	if err != nil {
		return err
	}
	rec := s.commands.get(sandboxID, p["cmdID"])
	if rec == nil {
		return errorf(CodeCommandNotFound, "command %q not found in session %q", p["cmdID"], sessionID)
	}

	_, exitCode, finished := rec.snapshot()
	if r.URL.Query().Get("wait") == "true" && !finished {
		// The command is still running and the client asked for its outcome.
		// There is no "wait for it" here: this endpoint answers, it does not
		// block on a guest, and a 409 says so without pretending.
		return errorf(CodeCommandNotFinished, "command %q has not finished", p["cmdID"])
	}
	if apiErr := rec.failure(); apiErr != nil {
		// Finished, but with no exit code to give: Wait failed, so the command
		// FAILED in a way that is not a number. Both forms get the reason —
		// 409 is reserved for "not yet", and a client retries it until it gives
		// up, which is exactly the hang this answers instead.
		return apiErr
	}
	writeJSON(w, http.StatusOK, CommandResponse{Command: dtoWithExitCode(rec.dto, exitCode)})
	return nil
}

// handleCommandLogs serves GET .../cmd/{cmdID}/logs: the NDJSON replay a
// truncated client reads.
//
// Content-Type must be exactly application/x-ndjson or the SDK throws "Expected a
// stream of logs" (api-client.js:532). The body is pure {stream,data} records —
// no command record, because getLogsStream runs every chunk through LogLine.parse
// and a command record would fail the discriminated union.
func (s *Server) handleCommandLogs(w http.ResponseWriter, r *http.Request, p Params) error {
	sandboxID, sessionID, err := s.commandLookup(p)
	if err != nil {
		return err
	}
	rec := s.commands.get(sandboxID, p["cmdID"])
	if rec == nil {
		return errorf(CodeCommandNotFound, "command %q not found in session %q", p["cmdID"], sessionID)
	}

	lines, _, _ := rec.snapshot()
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			// The client stopped reading. The record is already in memory, so
			// this is the end of this response and nothing else.
			return nil
		}
	}
	return nil
}

// commandLookup resolves the path parameters to a sandbox id, or returns the
// error the client should receive.
//
// It is sessionForServing: the strict parse, the epoch check and the state
// table, in one place, so the cmd-get, logs and stdin routes refuse exactly as
// the command route does. It used to be a prefix strip plus a bare existence
// check, which after resume would have resolved "sess_a_2" to the sandbox "a_2"
// — a different sandbox sharing a prefix — and served a command on a stopped one.
func (s *Server) commandLookup(p Params) (sandboxID, sessionID string, err error) {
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
	case errors.Is(err, app.ErrSandboxStopped):
		// 410: the resume signal. withResume answers it by sending
		// GET ?resume=true, which now boots a new epoch.
		return errorf(CodeSandboxStopped,
			"session %q: the sandbox is stopped; resume it (GET ?resume=true) or create a new one", sessionID)
	case errors.Is(err, domain.ErrSandboxNotFound):
		return errorf(CodeSandboxNotFound, "session %q: sandbox not found", sessionID)
	case errors.Is(err, domain.ErrNotReady):
		return errorf(CodeSandboxNotReady, "session %q: %v", sessionID, err)
	case errors.Is(err, domain.ErrMachineNotFound):
		// A Ready aggregate whose handle is gone: 409, the same answer the stop
		// route gives. A command that raced a stop is re-read by state in the use
		// case and arrives here as ErrSandboxStopped/Stopping/Snapshotting.
		return errorf(CodeSandboxNotReady, "session %q: %v", sessionID, err)
	default:
		return errorf(CodeInternal, "run command in session %q: %v", sessionID, err)
	}
}

// writeNDJSON writes one record and flushes it. One Write for the record keeps a
// line atomic; the flush is what makes it visible before the command ends.
func writeNDJSON(w http.ResponseWriter, f http.Flusher, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if _, err := w.Write(line); err != nil {
		return err
	}
	f.Flush()
	return nil
}

// finishedDTO is the record a finished command answers with: the metadata, plus
// the exit code as a number.
func finishedDTO(rec *commandRecord) CommandDTO {
	_, exitCode, _ := rec.snapshot()
	return dtoWithExitCode(rec.dto, exitCode)
}

// dtoWithExitCode copies the metadata and sets the exit code, so the record's
// own dto (which is the null-exitCode metadata the POST answered with) is never
// mutated.
func dtoWithExitCode(dto CommandDTO, exitCode *int) CommandDTO {
	out := dto
	if exitCode != nil {
		c := *exitCode
		out.ExitCode = &c
	}
	return out
}

// envList flattens a wire env object into the KEY=VALUE form the port takes, in
// sorted key order so two runs of the same request start the same process.
func envList(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

// nonNilArgs makes args an array on the wire rather than null: Command declares
// `args: z.array(z.string())` (validators.js:143), and a null is not an array.
func nonNilArgs(args []string) []string {
	if args == nil {
		return []string{}
	}
	return args
}

// commandIDs mints command ids.
//
// A mutex-guarded sequence, not a random value: the id is scoped by its sandbox
// (commandKey), and a readable "cmd_1", "cmd_2" makes a log or a bug report
// legible. A sequence cannot collide within this process, which is the only
// lifetime a record has.
type commandIDs struct {
	mu  sync.Mutex
	seq uint64
}

// nextID returns the next command id.
func (ids *commandIDs) nextID() string {
	ids.mu.Lock()
	defer ids.mu.Unlock()
	ids.seq++
	return "cmd_" + strconv.FormatUint(ids.seq, 10)
}
