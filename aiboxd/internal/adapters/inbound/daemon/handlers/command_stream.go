package handlers

import (
	"context"
	"encoding/json"
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/domain/command"
)

// detachRest takes over a stream whose client has gone: it keeps reading the SAME
// channel (one consumer per channel, always) and records what arrives, so the
// logs replay and the finish marker are complete. It returns when both streams
// have ended.
//
// It is the disconnect path and the failed-Wait path. Neither kills the command:
// internal/domain/command/ports/exec_stream.go:46-54 — "Cancelling a caller's context — for example because an
// HTTP client disconnected — must not kill the guest process."
func (s *Deps) detachRest(stream command.ExecStream, rec *command.CommandRecord, lines <-chan lineRef, open *int, done chan int) {
	// `done` is nil when the caller already has the code (the select consumed
	// it). Receiving from a nil channel blocks forever, so every send below is
	// guarded by exactly that: "nobody has the code yet".
	waiting := done != nil
	for *open > 0 {
		l := <-lines
		if l.chunk != nil {
			rec.AppendLog(l.stream, string(l.chunk))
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
					rec.Finish(c)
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
			rec.Finish(c)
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
func (s *Deps) failRecord(rec *command.CommandRecord) *httpx.APIError {
	apiErr := httpx.Errorf(httpx.CodeInternal, "command %q: the exit code could not be obtained", s.Records.DTOOf(rec).ID)
	rec.Fail(&command.Failure{Code: apiErr.Err.Code, Message: apiErr.Err.Message})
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
func (s *Deps) failCommand(w http.ResponseWriter, flusher http.Flusher, stream command.ExecStream, rec *command.CommandRecord, lines <-chan lineRef, open *int, done chan int) error {
	apiErr := s.failRecord(rec)
	s.detachRest(stream, rec, lines, open, done)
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
func (s *Deps) detach(stream command.ExecStream, rec *command.CommandRecord) {
	go func() {
		lines := make(chan lineRef, 1)
		go s.readStream(lines, "stdout", stream.Stdout())
		go s.readStream(lines, "stderr", stream.Stderr())

		open := 2
		go func() {
			res, err := stream.Wait(context.Background())
			if err == nil {
				rec.Finish(int(res.ExitCode))
			} else {
				// No reader of this body will ever be told: the command was
				// answered before it ran. The failure still has to be the
				// record's outcome, or the finish marker answers 409 forever.
				s.failRecord(rec)
			}
			for open > 0 {
				l := <-lines
				if l.chunk != nil {
					rec.AppendLog(l.stream, string(l.chunk))
				}
				if l.eof {
					open--
				}
			}
			_ = stream.Close()
		}()
	}()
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
