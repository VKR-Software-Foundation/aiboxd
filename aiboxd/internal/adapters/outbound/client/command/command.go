package command

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"aiboxd/internal/adapters/outbound/client/transport"
)

// Exec runs argv in the session, forwarding its output to stdout and stderr as
// it arrives, and returns the command's exit code.
//
// # The protocol, and why it is two steps
//
// The command route answers its WAITING form as newline-delimited JSON only when
// the request carries `wait`: the presence of the key is what selects it.
// Without it the route answers the DETACHED metadata and streams nothing to this
// client.
//
// The stream's records are: the metadata (exitCode null), zero or more
// {stream,data} records, then the finish record (exitCode a number). A stream
// that ends without the finish record is TRUNCATED — the daemon detached it,
// the connection dropped, or the server died — and the finish marker
// GET .../cmd/{id}?wait=true is asked for the number instead (the SDK's own
// recovery path, which the daemon serves from its command registry). While the
// command still runs the marker answers 409 command_not_finished, which is
// retried rather than reported.
//
// # Output is written as it arrives
//
// Each {stream,data} record is written to its writer at the moment it is read,
// not collected and written at the end. A user watching `aiboxd exec` must see
// the command's output while it runs — that is the whole difference between this
// and reading the result afterwards.
//
// # The exit code is the command's, never invented
//
// The returned code is the finish record's number (or the marker's). When it
// cannot be obtained within pollTimeout, the result is an error and -1: a
// caller must not be able to mistake "unknown" for a command that succeeded.
func Exec(ctx context.Context, c *transport.Client, sessionID string, argv []string, stdout, stderr io.Writer) (int, error) {
	if len(argv) == 0 {
		return -1, errors.New("no command to run")
	}
	wait := true
	req := commandRequest{
		Command: argv[0],
		Args:    argv[1:],
		Wait:    &wait,
	}

	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/cmd"
	body, err := transport.MarshalJSON(req, "command request")
	if err != nil {
		return -1, err
	}
	httpReq, err := c.StreamingRequest(ctx, http.MethodPost, path, bytes.NewReader(body))
	if err != nil {
		return -1, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/x-ndjson")

	// No client Timeout on this request: the stream lives as long as the command.
	// The caller's ctx is what bounds it, which is the same rule the daemon's own
	// server follows (no WriteTimeout, because a command response stays open).
	resp, err := c.StreamingDo(httpReq)
	if err != nil {
		return -1, fmt.Errorf("POST %s: %w", path, err)
	}
	defer resp.Body.Close()

	if !transport.IsSuccess(resp) {
		return -1, transport.ReadAPIError(resp)
	}

	cmdID, code, finished, err := consumeStream(resp.Body, stdout, stderr)
	if err != nil {
		return -1, err
	}
	if finished {
		return code, nil
	}
	if cmdID == "" {
		return -1, errors.New("the command stream carried no command id, so its outcome " +
			"cannot be asked for")
	}

	// The recovery path: ask the finish marker. A truncated stream is the SDK's
	// own expected case, so it is not an error by itself.
	code, err = pollFinish(ctx, c, sessionID, cmdID)
	if err != nil {
		return -1, err
	}
	return code, nil
}

// StartDetached starts argv in the session and returns at once, leaving the
// command running in the daemon. attachStdin asks the daemon to keep the
// command's stdin open so a later Stdin call can write to it.
//
// # Why the body omits wait
//
// The command route selects the DETACHED form by the ABSENCE of `wait`, not by
// wait:false — so this request leaves the key out entirely (commandRequest's
// pointer stays nil). The answer is the plain-JSON CommandResponse the detached
// branch writes; the daemon's background reader keeps recording the output for a
// later Logs replay, which is what makes the command recoverable rather than
// abandoned.
func StartDetached(ctx context.Context, c *transport.Client, sessionID string, argv []string, attachStdin bool) (Command, error) {
	if len(argv) == 0 {
		return Command{}, errors.New("no command to start")
	}
	req := commandRequest{
		Command:     argv[0],
		Args:        argv[1:],
		AttachStdin: attachStdin,
	}
	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/cmd"

	var out commandResponse
	body, err := transport.MarshalJSON(req, "command request")
	if err != nil {
		return Command{}, err
	}
	resp, err := c.Send(ctx, http.MethodPost, path, body, "application/x-ndjson")
	if err != nil {
		return Command{}, err
	}
	defer resp.Body.Close()
	if !transport.IsSuccess(resp) {
		return Command{}, transport.ReadAPIError(resp)
	}
	if err := transport.DecodeBody(resp.Body, &out, path); err != nil {
		return Command{}, err
	}
	return out.Command, nil
}
