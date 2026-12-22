package transport

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// The shared transport: the two request shapes every verb goes through, and the
// one place a non-2xx becomes a typed error.
//
// THREE KINDS OF REQUEST, AND THE TIMEOUT THEY INHERIT
//
//   - Do is the ordinary JSON request/response. It is bounded by the client's
//     DefaultTimeout unless the caller's http.Client set its own.
//   - Send is a request whose body is already encoded and whose response the
//     caller reads itself (StartDetached, the stdin writes). It inherits the
//     same bound, because both of its callers read one small JSON answer and a
//     daemon that accepted the connection and then stalled must fail the call
//     rather than hang the CLI.
//   - The STREAMING paths (Exec's NDJSON wait stream, readLogs' replay,
//     WriteFiles' archive upload and ReadFile's response) clear the timeout,
//     because there the body arrives or departs over time and a fixed cap
//     would truncate a long command, a large upload or a large file. The
//     caller's ctx is their only bound.

// Do performs one JSON request and returns the decoded response.
//
// The caller's body is marshaled to JSON; out, when non-nil, receives the
// response body. A non-2xx is turned into *Error HERE, so no verb can
// accidentally treat a 4xx/5xx body as the answer — the "a non-2xx must never be
// reported as success" rule is one function rather than a convention at five
// call sites.
func (c *Client) Do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	if c.base == "" {
		return errNoDaemonAddress
	}
	var rdr io.Reader
	contentType := ""
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode the %s request: %w", path, err)
		}
		rdr = bytes.NewReader(b)
		contentType = "application/json"
	}
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := c.buildRequest(ctx, method, u, rdr, contentType, "application/json")
	if err != nil {
		return err
	}
	resp, err := c.httpFor().Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, u, err)
	}
	defer resp.Body.Close()

	if !IsSuccess(resp) {
		return ReadAPIError(resp)
	}
	if out == nil {
		return nil
	}
	return DecodeBody(resp.Body, out, path)
}

// Send performs a request with a JSON body and the caller's Accept, returning the
// response for the caller to read. A nil body sends no body and no Content-Type.
//
// THE STREAMING PATHS DO NOT USE THIS: see the file comment.
func (c *Client) Send(ctx context.Context, method, path string, body []byte, accept string) (*http.Response, error) {
	if c.base == "" {
		return nil, errNoDaemonAddress
	}
	var rdr io.Reader
	contentType := ""
	if body != nil {
		rdr = bytes.NewReader(body)
		contentType = "application/json"
	}
	req, err := c.buildRequest(ctx, method, c.base+path, rdr, contentType, accept)
	if err != nil {
		return nil, err
	}
	return c.httpFor().Do(req)
}

// StreamingRequest builds a request whose body arrives or departs OVER TIME,
// so the client's fixed Timeout must not be applied: the caller's ctx is the
// bound.
//
// It exists so the four streaming call sites cannot drift apart on that rule —
// Exec, readLogs, WriteFiles' archive upload and ReadFile's response (the
// latter two read their response at once, but the body can be large and the
// timeout would cut it mid-flight).
func (c *Client) StreamingRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, fmt.Errorf("build the %s request: %w", method, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	return req, nil
}

// StreamingDo sends a request built by StreamingRequest with the client's fixed
// Timeout cleared, so the caller's ctx is the only bound.
func (c *Client) StreamingDo(req *http.Request) (*http.Response, error) {
	httpc := *c.http
	httpc.Timeout = 0
	return httpc.Do(req)
}

// MarshalJSON encodes one request body, naming the request when it cannot.
func MarshalJSON(v any, what string) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode the %s: %w", what, err)
	}
	return b, nil
}

// DecodeBody decodes one response body, naming the route when it cannot.
func DecodeBody(r io.Reader, out any, path string) error {
	if err := json.NewDecoder(r).Decode(out); err != nil {
		return fmt.Errorf("decode the %s response: %w", path, err)
	}
	return nil
}

// IsSuccess reports whether the daemon answered with a 2xx.
func IsSuccess(resp *http.Response) bool {
	return resp.StatusCode >= 200 && resp.StatusCode <= 299
}

// buildRequest creates one request with the shared headers: Content-Type when a
// body is present, the caller's Accept, and the bearer credential the daemon
// accepts and nowhere else.
func (c *Client) buildRequest(ctx context.Context, method, u string, body io.Reader, contentType, accept string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, fmt.Errorf("build the %s request: %w", method, err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	return req, nil
}

// httpFor returns a copy of the caller's http.Client with the client's timeout
// applied when the caller did not set one.
func (c *Client) httpFor() *http.Client {
	httpc := *c.http
	if httpc.Timeout == 0 {
		httpc.Timeout = c.timeout
	}
	return &httpc
}
