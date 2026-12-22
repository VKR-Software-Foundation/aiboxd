package client

import (
	"aiboxd/internal/adapters/outbound/client/transport"
)

// Options configures a Client. Zero values take the production defaults, so
// Options{} is a working client.
type Options = transport.Options

// Client speaks to one daemon.
//
// It is a thin facade over the slice's cohesive subpackages; the fields are
// settable through New, so a caller cannot half-configure one.
type Client struct {
	t *transport.Client
}

// New returns a client for the daemon at base ("host:port" or a URL) presenting
// token on every request.
//
// base is accepted with or without a scheme and with or without a path: an
// operator writes what `-http` holds (`127.0.0.1:8081`), and the daemon prints
// `http://...`. Both mean one thing, so both are accepted rather than refused
// with a lecture about schemes.
func New(base, token string, opts Options) *Client {
	return &Client{t: transport.New(base, token, opts)}
}
