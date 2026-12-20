// Package transport is the rpc seam between the kata adapter and a kata-agent.
//
// It exists so the adapter above it never handles a socket, a codec or a
// status code: it asks for a service and a method by name and hands over the
// generated request and response structs. Everything below that line — the
// message framing, the stream ids, the protobuf wire format — belongs to
// github.com/containerd/ttrpc and to the generated bindings, and is not
// reimplemented here.
package transport

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/containerd/ttrpc"
)

// ErrDial is wrapped by every failure to reach the agent socket, so a caller
// can tell "the VM's agent is not there yet" apart from "the call failed".
var ErrDial = errors.New("kata transport: cannot reach the agent socket")

// Client is a unary ttrpc client bound to one agent socket.
//
// The zero value is not usable; construct with New (a socket that speaks ttrpc
// directly, such as a test server) or NewVsock (Firecracker's muxer, which needs
// the text handshake first), and release with Close. A Client is safe for
// concurrent use, because the underlying ttrpc.Client multiplexes calls over its
// streams.
type Client struct {
	conn   net.Conn
	client *ttrpc.Client
	// hostPort is the port the muxer reported in its OK reply, i.e. the
	// host-side port it allocated. It is zero for a client built with New.
	// Nothing branches on it; it exists because it is the only evidence a
	// handshake succeeded and is worth logging when a sandbox misbehaves.
	hostPort uint32
}

// HostPort returns the host-side port the muxer allocated for this connection,
// or zero when the client was built with New and no handshake happened.
func (c *Client) HostPort() uint32 {
	if c == nil {
		return 0
	}
	return c.hostPort
}

// New dials the agent's unix socket and returns a client for it.
//
// The dial happens here, not on the first Call: an unreachable agent is a
// configuration or lifecycle error the caller should see while wiring the
// sandbox together, not in the middle of an operation that already has side
// effects to compensate.
func New(udsPath string) (*Client, error) {
	if udsPath == "" {
		return nil, fmt.Errorf("%w: empty socket path", ErrDial)
	}
	conn, err := net.DialTimeout("unix", udsPath, 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("%w: dial %s: %w", ErrDial, udsPath, err)
	}
	return &Client{conn: conn, client: ttrpc.NewClient(conn)}, nil
}

// Call issues one unary request and unmarshals the reply into resp.
//
// A non-OK status from the agent is returned as the error ttrpc produced, so
// the code and message survive; it is never reported as success with an empty
// response. A nil error therefore means the agent really did answer OK.
func (c *Client) Call(ctx context.Context, service, method string, req, resp any) error {
	if c == nil || c.client == nil {
		return fmt.Errorf("%w: client is not constructed", ErrDial)
	}
	if err := c.client.Call(ctx, service, method, req, resp); err != nil {
		return fmt.Errorf("kata transport: %s.%s: %w", service, method, err)
	}
	return nil
}

// Close releases the connection. It is safe to call more than once.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	var errs []error
	if c.client != nil {
		if err := c.client.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if c.conn != nil {
		if err := c.conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
