package command

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"aiboxd/internal/adapters/outbound/client/transport"
	"aiboxd/internal/adapters/outbound/client/wire"
)

// pollTimeout bounds how long Exec waits for the exit code after the POST's
// stream has ended without one. A command that cannot finish within it is an
// ERROR, never a fake 0.
const pollTimeout = 5 * time.Minute

// consumeStream reads the NDJSON stream, writing each {stream,data} record to its
// writer as it arrives, and reports the command id, the exit code when the finish
// record arrived, and whether it did.
func consumeStream(r io.Reader, stdout, stderr io.Writer) (cmdID string, code int, finished bool, err error) {
	sc := bufio.NewScanner(r)
	// The default 64 KiB line limit is a real one: a chunk of guest output is
	// carried inside one JSON string, and a command that writes a large buffer at
	// once exceeds it. Raise it rather than fail a legitimate stream.
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)

	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		// A record is either a command (metadata or finish), a log line, or the
		// daemon's terminal error record. The first two are what the SDK parses;
		// the third is how this daemon ends a stream whose exit code it could not
		// obtain (a reader failed), in the SDK's own in-band shape:
		// {"stream":"error","data":{"code","message"}}. The SDK throws it as
		// StreamError, so this client does the same AT ONCE: the stream has
		// already named the failure, and falling through to the finish marker
		// would spin on 409 until pollTimeout and report a 5-minute "outcome
		// unknown" instead.
		//
		// `Error` also accepts the older {"error":{...}} envelope, so a daemon
		// and client at different versions still agree; the daemon emits only
		// the SDK shape.
		var probe struct {
			Command *Command         `json:"command"`
			Stream  string           `json:"stream"`
			Data    json.RawMessage  `json:"data"`
			Error   *wire.ErrorEntry `json:"error"`
		}
		if err := json.Unmarshal(line, &probe); err != nil {
			return "", 0, false, fmt.Errorf("decode a command stream record: %w", err)
		}
		switch {
		case probe.Stream == "error":
			// data is an OBJECT here, but a STRING on a log line, so it is kept
			// raw until stream has told us which it is. Decoding it eagerly would
			// reject every log record as malformed.
			var entry wire.ErrorEntry
			if err := json.Unmarshal(probe.Data, &entry); err != nil {
				return "", 0, false, fmt.Errorf("decode the stream's error record: %w", err)
			}
			return "", 0, false, &transport.Error{
				Status:  http.StatusInternalServerError,
				Code:    entry.Code,
				Message: entry.Message,
			}
		case probe.Error != nil:
			return "", 0, false, &transport.Error{
				Status:  http.StatusInternalServerError,
				Code:    probe.Error.Code,
				Message: probe.Error.Message,
			}
		case probe.Command != nil:
			if probe.Command.ID != "" {
				cmdID = probe.Command.ID
			}
			if probe.Command.ExitCode != nil {
				code, finished = *probe.Command.ExitCode, true
			}
		case probe.Stream != "":
			var rec logRecord
			if err := json.Unmarshal(line, &rec); err != nil {
				return "", 0, false, fmt.Errorf("decode a log record: %w", err)
			}
			// WRITTEN NOW, not collected: this is the line that makes the output
			// live. Flushing is the writer's business (a terminal is
			// line-buffered; a pipe is unbuffered).
			w := stdout
			if rec.Stream == "stderr" {
				w = stderr
			}
			if w != nil {
				if _, err := io.WriteString(w, rec.Data); err != nil {
					return "", 0, false, fmt.Errorf("write the command's %s: %w", rec.Stream, err)
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		// A stream cut off mid-line is the truncation the marker exists for, so it
		// is not fatal here: whatever id was read is still usable. Only a decode
		// failure above stops the read.
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			return "", 0, false, fmt.Errorf("read the command stream: %w", err)
		}
	}
	return cmdID, code, finished, nil
}

// pollFinish asks the finish marker until the command has a code.
//
// command_not_finished is the ONE code retried: it is the marker's honest "not
// yet", and it is what a fast command's truncation looks like. Every other
// failure — a 404 for an evicted record, a 401, a 500 — means this client cannot
// learn the outcome, which is an error.
func pollFinish(ctx context.Context, c *transport.Client, sessionID, cmdID string) (int, error) {
	deadline := time.Now().Add(pollTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/cmd/" + url.PathEscape(cmdID)
	query := url.Values{"wait": []string{"true"}}

	for {
		var out commandResponse
		err := c.Do(ctx, http.MethodGet, path, query, nil, &out)
		switch {
		case err == nil:
			if out.Command.ExitCode == nil {
				// A malformed marker: it answered 200 without the number its
				// contract requires. Not retried, because retrying a server that
				// does not implement its own contract only delays the report.
				return -1, fmt.Errorf("command %s finished without an exit code", cmdID)
			}
			return *out.Command.ExitCode, nil
		case errors.Is(err, &transport.Error{Code: transport.CodeCommandNotFinished}):
			// Not yet. Fall through to the wait below.
		default:
			return -1, err
		}

		if !time.Now().Before(deadline) {
			return -1, fmt.Errorf("command %s did not report an exit code within %s; "+
				"its outcome is unknown", cmdID, pollTimeout)
		}
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case <-time.After(c.PollInterval()):
		}
	}
}
