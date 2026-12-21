package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// The shared transport: the two request shapes every verb goes through, and the
// one place a non-2xx becomes a typed error.
//
// THREE KINDS OF REQUEST, AND THE TIMEOUT THEY INHERIT
//
//   - do (client.go) is the ordinary JSON request/response. It is bounded by the
//     client's DefaultTimeout unless the caller's http.Client set its own.
//   - send is a request whose body is already encoded and whose response the
//     caller reads itself (StartDetached, the stdin writes). It inherits the
//     same bound, because both of its callers read one small JSON answer and a
//     daemon that accepted the connection and then stalled must fail the call
//     rather than hang the CLI.
//   - The STREAMING paths (Exec's NDJSON wait stream, readLogs' replay,
//     WriteFiles' archive upload and ReadFile's response) clear the timeout,
//     because there the body arrives or departs over time and a fixed cap
//     would truncate a long command, a large upload or a large file. The
//     caller's ctx is their only bound.

// send performs a request with a JSON body and the caller's Accept, returning the
// response for the caller to read. A nil body sends no body and no Content-Type.
//
// THE STREAMING PATHS DO NOT USE THIS: see the file comment.
func (c *Client) send(ctx context.Context, method, path string, body []byte, accept string) (*http.Response, error) {
	if c.base == "" {
		return nil, errNoDaemonAddress
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rdr)
	if err != nil {
		return nil, fmt.Errorf("build the %s request: %w", method, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Authorization", "Bearer "+c.token)

	httpc := *c.http
	if httpc.Timeout == 0 {
		httpc.Timeout = c.timeout
	}
	return httpc.Do(req)
}

// streamingRequest builds a request whose body arrives or departs OVER TIME,
// so the client's fixed Timeout must not be applied: the caller's ctx is the
// bound.
//
// It exists so the four streaming call sites cannot drift apart on that rule —
// Exec, readLogs, WriteFiles' archive upload and ReadFile's response (the
// latter two read their response at once, but the body can be large and the
// timeout would cut it mid-flight).
func (c *Client) streamingRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, fmt.Errorf("build the %s request: %w", method, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	return req, nil
}

// streamingDo sends a request built by streamingRequest with the client's fixed
// Timeout cleared, so the caller's ctx is the only bound.
func (c *Client) streamingDo(req *http.Request) (*http.Response, error) {
	httpc := *c.http
	httpc.Timeout = 0
	return httpc.Do(req)
}

// marshalJSON encodes one request body, naming the request when it cannot.
func marshalJSON(v any, what string) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode the %s: %w", what, err)
	}
	return b, nil
}

// decodeBody decodes one response body, naming the route when it cannot.
func decodeBody(r io.Reader, out any, path string) error {
	if err := json.NewDecoder(r).Decode(out); err != nil {
		return fmt.Errorf("decode the %s response: %w", path, err)
	}
	return nil
}

// isSuccess reports whether the daemon answered with a 2xx.
func isSuccess(resp *http.Response) bool {
	return resp.StatusCode >= 200 && resp.StatusCode <= 299
}
