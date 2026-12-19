package main

import (
	"bufio"
	"fmt"
	"net"
	"strings"
)

// connectVsockConn performs Firecracker's in-band vsock handshake over an
// already-established Unix stream: it writes "CONNECT <guestPort>\n" and reads
// back "OK <hostPort>\n".
//
// <hostPort> is the host-side port Firecracker allocated for this muxer
// connection (starting near 2^30 and counting up). It is NOT the guest port we
// asked for, so it is returned purely for logging and must not be compared
// against guestPort. A connection is only established if Firecracker replies
// "OK "; if nobody is listening in the guest, it closes the socket instead.
func connectVsockConn(raw net.Conn, guestPort uint32) (net.Conn, uint32, error) {
	if _, err := fmt.Fprintf(raw, "CONNECT %d\n", guestPort); err != nil {
		raw.Close()
		return nil, 0, fmt.Errorf("write CONNECT %d: %w", guestPort, err)
	}

	r := bufio.NewReader(raw)
	line, err := r.ReadString('\n')
	if err != nil {
		raw.Close()
		return nil, 0, fmt.Errorf("read handshake response for port %d: %w", guestPort, err)
	}
	line = strings.TrimRight(line, "\r\n")

	if !strings.HasPrefix(line, "OK ") {
		raw.Close()
		return nil, 0, fmt.Errorf("vsock handshake rejected for port %d: %q", guestPort, line)
	}

	var hostPort uint32
	if _, err := fmt.Sscanf(line, "OK %d", &hostPort); err != nil {
		raw.Close()
		return nil, 0, fmt.Errorf("unparsable handshake response %q: %w", line, err)
	}

	// r may hold buffered bytes past the newline; keep them by returning a
	// conn that drains r first.
	if r.Buffered() > 0 {
		return &prefixedConn{Conn: raw, r: r}, hostPort, nil
	}
	return raw, hostPort, nil
}

// prefixedConn lets leftover bytes in a bufio.Reader be read before falling
// through to the socket.
type prefixedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *prefixedConn) Read(p []byte) (int, error) {
	if c.r != nil && c.r.Buffered() > 0 {
		return c.r.Read(p)
	}
	return c.Conn.Read(p)
}
