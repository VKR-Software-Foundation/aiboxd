package handlers

import (
	"context"
	"encoding/json"
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/command"
)

// drainState is everything a background drain needs after the handler stops
// consuming a stream: the stream itself, the readers' channel, how many EOF
// markers are still owed, and the Wait outcome (or the channel it will arrive
// on). One drain helper consumes it so the detached form and the handoff from
// the waiting form share one set of invariants: one consumer per channel,
// Close exactly once, Finish/failRecord exactly once after all logs are
// appended.
type drainState struct {
	stream   command.ExecStream
	lines    <-chan lineRef
	open     int
	done     <-chan int
	haveCode bool
	code     int
	failed   bool
}

// drainStream drains the readers to both EOFs, remembers the Wait outcome as it
// arrives, records Finish or failRecord only AFTER the drain (so a logs replay
// is complete when the finish marker answers), and closes the stream once.
//
// `done` is nil when the caller already consumed the code or the failure;
// a non-nil `done` is the waiting form's channel: a send carries the code and
// a close carries a failed Wait.
func (s *Deps) drainStream(st drainState, rec *command.CommandRecord) {
	waiting := st.done != nil
	for st.open > 0 {
		l := <-st.lines
		if l.chunk != nil {
			rec.AppendLog(l.stream, string(l.chunk))
		}
		if l.eof {
			st.open--
		}
		// Consume a Wait outcome as soon as it arrives, but remember it: the
		// record must not answer finished while buffered output is still
		// unappended.
		if waiting {
			select {
			case c, ok := <-st.done:
				waiting = false
				if ok {
					st.haveCode = true
					st.code = c
				} else {
					st.failed = true
				}
			default:
			}
		}
	}
	if waiting {
		if c, ok := <-st.done; ok {
			st.haveCode = true
			st.code = c
		} else {
			st.failed = true
		}
	}
	switch {
	case st.haveCode:
		rec.Finish(st.code)
	case st.failed:
		s.failRecord(rec)
	}
	_ = st.stream.Close()
}

// detachRest hands a stream whose client has gone to a tracked background drain.
// It returns immediately so the handler is never pinned on a wedged guest
// stream; the drain keeps reading the SAME channel (one consumer per channel,
// always) and records what arrives, so the logs replay and the finish marker
// are complete.
//
// It is the disconnect path, the failed-Wait path and the write-error path.
// None kills the command: internal/domain/command/ports/exec_stream.go:46-54 —
// "Cancelling a caller's context — for example because an HTTP client
// disconnected — must not kill the guest process."
func (s *Deps) detachRest(st drainState, rec *command.CommandRecord) {
	s.detached.Add(1)
	go func() {
		defer s.detached.Done()
		s.drainStream(st, rec)
	}()
}

// failRecord gives rec its terminal failed state: the exit code could not be
// obtained.
//
// It is the ONE description of that outcome, so the NDJSON body, the finish
// marker and every recovery path say the same thing about the same command.
func (s *Deps) failRecord(rec *command.CommandRecord) *httpx.APIError {
	apiErr := s.failureError(rec)
	rec.Fail(&command.Failure{Code: apiErr.Err.Code, Message: apiErr.Err.Message})
	return apiErr
}

// failureError builds the failed-command error without recording it yet. It is
// split out so failCommand can write the body's in-band error record now while
// the tracked drain records the same failure after the remaining output is
// appended.
func (s *Deps) failureError(rec *command.CommandRecord) *httpx.APIError {
	return httpx.Errorf(httpx.CodeInternal, "command %q: the exit code could not be obtained", s.Records.DTOOf(rec).ID)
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
func (s *Deps) failCommand(w http.ResponseWriter, flusher http.Flusher, rec *command.CommandRecord, st drainState) error {
	apiErr := s.failureError(rec)
	st.failed = true
	st.done = nil
	s.detachRest(st, rec)
	_ = WriteNDJSON(w, flusher, errorRecord(apiErr))
	return nil
}

// readStream forwards one channel to the reader loop, marking EOF explicitly so
// the loop can count a closed channel without also counting a nil chunk as
// output.
//
// It has no context of its own on purpose: it stops when `chunks` closes. That is
// the only correct stop signal, because cancelling it could drop output the guest
// has already produced and that the logs replay must be able to serve
// (internal/domain/command/ports/exec_stream.go:46-51).
func (s *Deps) readStream(out chan<- lineRef, name string, chunks <-chan []byte) {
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
// (internal/domain/command/ports/exec_stream.go:110-114).
//
// The work is tracked before detach returns, so a daemon shutdown waits for a
// detached command's Finish/Close rather than abandoning it mid-flight.
func (s *Deps) detach(stream command.ExecStream, rec *command.CommandRecord) {
	lines := make(chan lineRef, 1)
	done := make(chan int, 1)
	s.detached.Add(1)
	go func() {
		defer s.detached.Done()
		go s.readStream(lines, "stdout", stream.Stdout())
		go s.readStream(lines, "stderr", stream.Stderr())
		go func() {
			res, err := stream.Wait(context.Background())
			if err != nil {
				// No reader of this body will ever be told: the command was
				// answered before it ran. The failure still has to be the
				// record's outcome, or the finish marker answers 409 forever.
				close(done)
				return
			}
			done <- int(res.ExitCode)
		}()
		s.drainStream(drainState{stream: stream, lines: lines, open: 2, done: done}, rec)
	}()
}

// finishWaiting writes the waiting form's terminal body record after both
// readers reached EOF: the SDK error record for a failed Wait, or the finish
// record carrying the guest's exit code. Every path above leaves the code
// recorded in the registry; Close is called exactly once on every branch.
func (s *Deps) finishWaiting(w http.ResponseWriter, flusher http.Flusher, rec *command.CommandRecord, stream command.ExecStream, failed, haveCode bool, code int) error {
	if failed {
		s.failRecord(rec)
		if err := WriteNDJSON(w, flusher, errorRecordFor(rec.Failure())); err != nil {
			_ = stream.Close()
			return nil
		}
		_ = stream.Close()
		return nil
	}
	if haveCode {
		rec.Finish(code)
	}
	// The finish record is the LAST write, and its exit code is the guest's,
	// unmasked (validators.js:150 requires a number here).
	if err := WriteNDJSON(w, flusher, dto.CommandResponse{Command: s.finishedDTO(rec)}); err != nil {
		_ = stream.Close()
		return nil
	}
	return stream.Close()
}

// writeNDJSON writes one record and flushes it. One Write for the record keeps a
// line atomic; the flush is what makes it visible before the command ends.
func WriteNDJSON(w http.ResponseWriter, f http.Flusher, v any) error {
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
func (s *Deps) finishedDTO(rec *command.CommandRecord) dto.CommandDTO {
	_, exitCode, _ := rec.Snapshot()
	return dtoWithExitCode(s.Records.DTOOf(rec), exitCode)
}
