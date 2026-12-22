// Package transport is the client slice's shared HTTP transport: construction,
// request shapes, timeout semantics and the one place a non-2xx becomes a typed
// error. It depends only on the standard library and the client's wire types.
package transport

import (
	"net/http"
	"strings"
	"time"
)

// DefaultTimeout is how long one non-streaming request may take. A create boots
// a sandbox, which is the longest of them; a read answers at once. It is not
// applied to Exec, whose stream lives as long as the command does — that is the
// caller's context's business.
const DefaultTimeout = 2 * time.Minute

// Options configures a transport client. Zero values take the production
// defaults, so Options{} is a working client.
type Options struct {
	// HTTP is the underlying client. Nil uses a new http.Client.
	HTTP *http.Client
	// Timeout bounds one non-streaming request. Zero uses DefaultTimeout.
	Timeout time.Duration
	// PollInterval is the wait between finish-marker polls. Zero uses 100ms.
	PollInterval time.Duration
}

// Client speaks to one daemon.
//
// The fields are settable through New, so a caller cannot half-configure one.
type Client struct {
	base     string
	token    string
	http     *http.Client
	timeout  time.Duration
	interval time.Duration
}

// New returns a client for the daemon at base ("host:port" or a URL) presenting
// token on every request.
//
// base is accepted with or without a scheme and with or without a path: an
// operator writes what `-http` holds (`127.0.0.1:8081`), and the daemon prints
// `http://...`. Both mean one thing, so both are accepted rather than refused
// with a lecture about schemes.
func New(base, token string, opts Options) *Client {
	hc := opts.HTTP
	if hc == nil {
		hc = &http.Client{}
	}
	timeout := opts.Timeout
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	interval := opts.PollInterval
	if interval == 0 {
		interval = 100 * time.Millisecond
	}
	return &Client{
		base:     normalizeBase(base),
		token:    token,
		http:     hc,
		timeout:  timeout,
		interval: interval,
	}
}

// PollInterval is the wait between finish-marker polls.
func (c *Client) PollInterval() time.Duration { return c.interval }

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
