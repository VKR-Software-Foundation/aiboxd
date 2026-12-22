package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"aiboxd/internal/adapters/outbound/client/transport"
)

// Stdin writes r into a command started with attachStdin and, by default, closes
// its stdin at EOF.
//
// # The probe
//
// The first request is `{}`. It is not redundant: it learns the running total of
// bytes the server has already accepted — so a caller resuming an interrupted
// feed starts from the right offset — and it cannot write or close anything,
// because an empty data field would be read at the guest as a CLOSE.
//
// # Offsets
//
// Every write carries an EXPLICIT offset: the stream position the next byte
// belongs at, advanced by the bytesWritten the server reports. An absent offset
// is 0 on the daemon, so a client that dropped it on the second write would
// resend from the start — which the ledger rejects as a gap only when it is past
// the total, and otherwise silently de-duplicates, hiding the bug.
//
// # A short write is a failure, not a lower count
//
// When the server accepts fewer bytes than were sent, the tail is gone from its
// memory and the pipe is POISONED. Reporting that as a success would tell the
// caller a stdin was delivered whole when it was not, so the call returns an
// error carrying the total that actually landed, and stops.
//
// # The close
//
// On EOF the client sends `{offset, close:true}` with no data unless Close is
// false. A close with no data is CloseStdin; a close with data is "write then
// close", which at EOF would resend bytes the pipe already has.
func Stdin(ctx context.Context, c *transport.Client, sessionID, cmdID string, r io.Reader, opts StdinOptions) (StdinResult, error) {
	if r == nil {
		return StdinResult{}, errors.New("no stdin to write")
	}
	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) +
		"/cmd/" + url.PathEscape(cmdID) + "/stdin"

	// The probe: an EMPTY body, which is the one spelling of "nothing to write and
	// nothing to close". A non-empty one here would be the request we are about to
	// make, so the probe is sent alone.
	res, err := postStdin(ctx, c, path, stdinRequest{})
	if err != nil {
		return StdinResult{}, err
	}
	// The probe's answer is the base every later offset is measured from, so a
	// negative one is refused here exactly as on the write path — before it can
	// address the first write at a negative position.
	if res.BytesWritten < 0 {
		return StdinResult{Command: res.Command},
			fmt.Errorf("stdin: the daemon reported bytesWritten %d, which is not a "+
				"stream position", res.BytesWritten)
	}
	offset := res.BytesWritten

	chunk := opts.ChunkSize
	if chunk <= 0 {
		chunk = StdinChunkBytes
	}
	buf := make([]byte, chunk)
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			data := buf[:n]
			off := offset
			// ASSIGN, do not declare: a `:=` here would shadow the outer res
			// and the -no-close path would then return the PROBE's answer —
			// bytesWritten 0 — instead of the total this stream delivered.
			res, err = postStdin(ctx, c, path, stdinRequest{Data: &data, Offset: &off})
			if err != nil {
				return StdinResult{Command: res.Command, BytesWritten: offset}, err
			}
			// A negative bytesWritten is not a short write to clamp: it is a
			// position no offset can be measured from, and carrying it forward
			// would address the next write at a negative offset — a different
			// request than the one meant. Refuse it before offset moves.
			if res.BytesWritten < 0 {
				return StdinResult{Command: res.Command, BytesWritten: offset},
					fmt.Errorf("stdin: the daemon reported bytesWritten %d, which is not a "+
						"stream position", res.BytesWritten)
			}
			offset = res.BytesWritten
			if res.BytesWritten-off < n {
				// The server took fewer than were sent: the rest is gone and the
				// pipe is poisoned, so a next write would fail anyway. Stop now
				// with the truth rather than advance past a hole.
				return res, fmt.Errorf("stdin: the daemon accepted %d of %d bytes at offset %d; "+
					"the rest cannot be delivered", res.BytesWritten-off, n, off)
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				return StdinResult{Command: res.Command, BytesWritten: offset}, rerr
			}
			break
		}
	}

	if !opts.Close {
		return res, nil
	}
	closeIt := true
	off := offset
	res, err = postStdin(ctx, c, path, stdinRequest{Offset: &off, Close: &closeIt})
	if err != nil {
		return res, err
	}
	return res, nil
}

// postStdin sends one stdin request and decodes the answer.
func postStdin(ctx context.Context, c *transport.Client, path string, req stdinRequest) (StdinResult, error) {
	body, err := transport.MarshalJSON(req, "stdin request")
	if err != nil {
		return StdinResult{}, err
	}
	resp, err := c.Send(ctx, http.MethodPost, path, body, "application/json")
	if err != nil {
		return StdinResult{}, err
	}
	defer resp.Body.Close()
	if !transport.IsSuccess(resp) {
		return StdinResult{}, transport.ReadAPIError(resp)
	}
	var out StdinResult
	if err := transport.DecodeBody(resp.Body, &out, path); err != nil {
		return StdinResult{}, err
	}
	return out, nil
}
