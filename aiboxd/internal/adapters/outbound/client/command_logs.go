package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// Logs replays a command's recorded output, splitting each {stream,data} record
// to stdout or stderr.
//
// The route answers Content-Type application/x-ndjson and a body of PURE log
// records — no command record, because the SDK parses every line as a LogLine
// (api-client.js:543, handlers/command_get.go:46-75). stream is "stdout" or
// "stderr"; anything else means this client would be guessing, so it is an error
// rather than silently routed to stdout.
//
// This is a finite replay, not a live tail, but it is NOT bounded by the normal
// client timeout: readLogs clears it, because a large recorded log streamed to a
// slow writer could otherwise be cut mid-record. The caller's ctx is the bound —
// pass a deadline when the replay must not outlast something.
func (c *Client) Logs(ctx context.Context, sessionID, cmdID string, stdout, stderr io.Writer) error {
	return c.readLogs(ctx, sessionID, cmdID, func(r io.Reader) error {
		sc := bufio.NewScanner(r)
		// One record's data is a chunk of guest output inside a JSON string; the
		// default 64 KiB line limit is small enough to miss a large write, so it
		// is raised rather than failing a legitimate replay.
		sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
		for sc.Scan() {
			line := bytes.TrimSpace(sc.Bytes())
			if len(line) == 0 {
				continue
			}
			var rec logRecord
			if err := json.Unmarshal(line, &rec); err != nil {
				return fmt.Errorf("decode a log record: %w", err)
			}
			var w io.Writer
			switch rec.Stream {
			case "stdout":
				w = stdout
			case "stderr":
				w = stderr
			default:
				return fmt.Errorf("the replay carries stream %q, which is neither stdout nor "+
					"stderr", rec.Stream)
			}
			if w != nil {
				if _, err := io.WriteString(w, rec.Data); err != nil {
					return fmt.Errorf("write the command's %s: %w", rec.Stream, err)
				}
			}
		}
		if err := sc.Err(); err != nil {
			return fmt.Errorf("read the log replay: %w", err)
		}
		return nil
	})
}

// LogsRaw replays a command's output and copies the body VERBATIM, records and
// all, for a caller that wants the NDJSON itself rather than the decoded streams.
// It is the same route as Logs, so the content type, the auth and the error
// handling are shared.
func (c *Client) LogsRaw(ctx context.Context, sessionID, cmdID string, w io.Writer) error {
	return c.readLogs(ctx, sessionID, cmdID, func(r io.Reader) error {
		if _, err := io.Copy(w, r); err != nil {
			return fmt.Errorf("copy the log replay: %w", err)
		}
		return nil
	})
}

// readLogs performs the GET and hands the body to consume, which is the only
// difference between Logs and LogsRaw.
func (c *Client) readLogs(ctx context.Context, sessionID, cmdID string, consume func(io.Reader) error) error {
	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) +
		"/cmd/" + url.PathEscape(cmdID) + "/logs"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return fmt.Errorf("build the GET request: %w", err)
	}
	req.Header.Set("Accept", "application/x-ndjson")
	req.Header.Set("Authorization", "Bearer "+c.token)

	// No client Timeout: a replay is written by the server and read by this
	// caller, and a slow writer at the far end must not truncate it mid-record.
	// ctx is the bound, the same rule Exec follows.
	httpc := *c.http
	httpc.Timeout = 0
	resp, err := httpc.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return readAPIError(resp)
	}
	return consume(resp.Body)
}
