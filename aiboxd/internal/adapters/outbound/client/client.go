// Package client is the HTTP client for a RUNNING aiboxd: the commands a
// human or a script types in order to drive the daemon's sandboxes.
//
// # Why the wire types are duplicated here
//
// This package deliberately does NOT import internal/adapters/inbound/daemon (the server). Its
// DTOs are a second, independent copy of the shapes the daemon renders, and that
// duplication is the point: a client that borrowed the server's types would
// compile happily through a wire change, because the server and the client would
// have changed together. The duplication is what turns "the daemon started
// emitting a different body" into two packages disagreeing instead of one package
// agreeing with itself. This package's tests therefore carry hand-written bodies,
// not the adapter's.
//
// The same reasoning rules out the error codes: the daemon's code strings are
// DATA on the wire, so they are read from the response, not referenced from the
// server package.
//
// # The standard library only
//
// It imports nothing but the standard library, and internal/adapters/outbound/client/tests pins
// that from both ends: a source scan over the non-test files, and `go list -deps`
// over the whole graph. A dependency on any aiboxd package — even the daemon
// itself — would re-couple the two readings of the wire.
//
// # What it is not
//
// It is not a second configuration chain. The address and the token come from
// the caller — the CLI resolves them through the SAME options chain `run` uses
// (flag, AIBOXD_*, config file, token file) — because a client with its own chain
// would be able to disagree with the daemon about which port and which credential
// are in force. New takes both as plain values for that reason.
//
// # How the file is split
//
// One file per VERB (sandbox, snapshot, command, files), the shared transport
// (transport.go) and the error type (errors.go). client.go holds the Client, its
// construction and the request helper every verb goes through.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultTimeout is how long one non-streaming request may take. A create boots
// a sandbox, which is the longest of them; a read answers at once. It is not
// applied to Exec, whose stream lives as long as the command does — that is the
// caller's context's business.
const DefaultTimeout = 2 * time.Minute

// Client speaks to one daemon.
//
// The fields are settable through New, plus the two documented test seams
// SetTimeout and SetPollInterval, so a caller cannot half-configure one.
type Client struct {
	base     string
	token    string
	http     *http.Client
	timeout  time.Duration
	interval time.Duration
}

// pollTimeout bounds how long Exec waits for the exit code after the POST's
// stream has ended without one. A command that cannot finish within it is an
// ERROR, never a fake 0.
const pollTimeout = 5 * time.Minute

// New returns a client for the daemon at base ("host:port" or a URL) presenting
// token on every request.
//
// base is accepted with or without a scheme and with or without a path: an
// operator writes what `-http` holds (`127.0.0.1:8081`), and the daemon prints
// `http://...`. Both mean one thing, so both are accepted rather than refused
// with a lecture about schemes.
func New(base, token string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{}
	}
	return &Client{
		base:     normalizeBase(base),
		token:    token,
		http:     hc,
		timeout:  DefaultTimeout,
		interval: 100 * time.Millisecond,
	}
}

// SetTimeout shortens the per-request timeout. It is exported as the client's
// named test seam: the tests in internal/adapters/outbound/client/tests prove a
// stalled daemon is bounded without waiting out the production default.
func (c *Client) SetTimeout(d time.Duration) { c.timeout = d }

// SetPollInterval shortens the wait between finish-marker polls. It is exported
// as the client's named test seam so the retry loop completes inside a test.
func (c *Client) SetPollInterval(d time.Duration) { c.interval = d }

// normalizeBase turns what an operator types into a URL prefix with no trailing
// slash. An empty base is returned as "" so the caller can report it as missing
// rather than dial "http://".
func normalizeBase(base string) string {
	b := strings.TrimSpace(base)
	if b == "" {
		return ""
	}
	if !strings.Contains(b, "://") {
		// A bare host:port is the daemon's own -http spelling. A bare "/path" is
		// not a daemon address, and net/url below will report it as one meaning
		// nothing rather than silently dialling this host.
		b = "http://" + b
	}
	return strings.TrimRight(b, "/")
}

// --- requests ---------------------------------------------------------------

// do performs one request and returns the response for the caller to read.
//
// The caller must close the body. A non-2xx is turned into *Error HERE, so no
// verb can accidentally treat a 4xx/5xx body as the answer — the "a non-2xx must
// never be reported as success" rule is one function rather than a convention at
// five call sites.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	if c.base == "" {
		return errors.New("no daemon address")
	}
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode the %s request: %w", path, err)
		}
		rdr = bytes.NewReader(b)
	}
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return fmt.Errorf("build the %s request: %w", method, err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// The daemon accepts the credential in this header and nowhere else.
	req.Header.Set("Authorization", "Bearer "+c.token)

	httpc := *c.http
	if httpc.Timeout == 0 {
		httpc.Timeout = c.timeout
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, u, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return readAPIError(resp)
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode the %s response: %w", path, err)
	}
	return nil
}
