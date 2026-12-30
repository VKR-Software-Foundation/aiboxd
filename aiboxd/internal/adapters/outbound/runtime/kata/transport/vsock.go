// This file holds the vsock entry point: the dial plus the text handshake
// Firecracker's muxer requires before it will carry ttrpc traffic.
package transport

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/containerd/ttrpc"
)

// ErrHandshake is wrapped by every failure of the vsock text handshake, so a
// caller can tell "the guest agent did not answer the muxer" from "the call
// failed" and from "the socket is unreachable" (ErrDial).
var ErrHandshake = errors.New("kata transport: vsock handshake failed")

// MaxHandshakeLineBytes caps the reply line. The real reply is "OK 5300000\n",
// about a dozen bytes, so the cap sits far above anything a muxer sends and far
// below anything worth reading: a peer that never sends a newline must not be
// able to grow this read without bound.
const MaxHandshakeLineBytes = 128

// HandshakeTimeout bounds the whole exchange when the caller's context carries
// no deadline of its own.
//
// A var rather than a const only so the tests can shrink it: waiting out five
// seconds per run would make the no-deadline path too slow to cover at all.
// Nothing outside this package reads it and it is never written outside a test.
var HandshakeTimeout = 5 * time.Second

// NewVsock dials the Firecracker vsock muxer at udsPath, performs the in-band
// handshake for guestPort, and returns a client bound to that one connection.
//
// kata-agent is not reachable by dialling its socket and speaking ttrpc: the
// socket belongs to the muxer, which parses each fresh connection as text
// before it will carry anything else. The protocol, as proven by
// demo/agent-probe/vsock.go and demo/agent-probe/main.go, is one request line
// and one reply line:
//
//	host writes:   "CONNECT 1024\n"
//	muxer replies: "OK 5300000\n"
//
// The reply's number is the HOST-side port the muxer allocated for this
// connection (it allocates from near 2^30 upwards), NOT the guest port that was
// requested; the two legitimately differ and are never compared. The reply's
// only meaning is that a guest listener existed — the muxer closes the socket
// without a reply when none did.
//
// The handshake happens before a ttrpc client is constructed on the conn, and
// no client is returned if it fails: the connection is closed rather than left
// half-handshaken. Failures are named (ErrDial, ErrHandshake) and say what was
// wrong, because a bare parse error here would be indistinguishable from a
// transport bug further up.
func NewVsock(ctx context.Context, udsPath string, guestPort uint32) (*Client, error) {
	if udsPath == "" {
		return nil, fmt.Errorf("%w: empty socket path", ErrDial)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var dialer net.Dialer
	if _, ok := ctx.Deadline(); !ok {
		dialer.Timeout = HandshakeTimeout
	}
	conn, err := dialer.DialContext(ctx, "unix", udsPath)
	if err != nil {
		return nil, fmt.Errorf("%w: dial %s: %w", ErrDial, udsPath, err)
	}

	wrap, _, err := Handshake(ctx, conn, guestPort)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if wrap != nil {
		conn = wrap(conn)
	}
	return &Client{conn: conn, client: ttrpc.NewClient(conn)}, nil
}

// errNoReply distinguishes a muxer that accepted and then closed without
// answering — the real refusal — from a read that failed for another reason.
var errNoReply = errors.New("muxer closed the connection without replying")

// errLineTooLong reports a reply that ran past MaxHandshakeLineBytes.
var errLineTooLong = errors.New("handshake reply line is too long")

// Handshake performs the text exchange on conn. It returns a wrapper to apply
// to conn when the muxer sent bytes past the reply's newline (those belong to
// the ttrpc stream and must not be swallowed), and the host-side port.
func Handshake(ctx context.Context, conn net.Conn, guestPort uint32) (func(net.Conn) net.Conn, uint32, error) {
	// One deadline for the whole exchange, taken from the caller's context so a
	// caller that already bounded the operation keeps its own bound.
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(HandshakeTimeout)
	}
	_ = conn.SetDeadline(deadline)
	// The deadline covers the handshake only; the caller's ctx governs the
	// calls that follow it.
	defer func() { _ = conn.SetDeadline(time.Time{}) }()

	// Closing the conn is what unblocks the read when ctx is cancelled without
	// a deadline; a parked read would otherwise outlive the caller. The watcher
	// is stopped and joined before success is reported, so a cancellation that
	// races the reply cannot close conn after Handshake returns.
	closedByCtx := make(chan struct{})
	stopWatch := context.AfterFunc(ctx, func() {
		_ = conn.Close()
		close(closedByCtx)
	})
	watchDone := false
	defer func() {
		if watchDone {
			return
		}
		if !stopWatch() {
			<-closedByCtx
		}
	}()
	// stopWatcher reports whether the watcher already closed conn (ctx fired)
	// before it could be stopped.
	stopWatcher := func() bool {
		watchDone = true
		if stopWatch() {
			return false
		}
		<-closedByCtx
		return true
	}

	if _, err := fmt.Fprintf(conn, "CONNECT %d\n", guestPort); err != nil {
		return nil, 0, HandshakeCtxErr(ctx, fmt.Errorf("write CONNECT %d: %w", guestPort, err))
	}

	r := bufio.NewReaderSize(conn, MaxHandshakeLineBytes)
	line, err := readLine(r)
	if err != nil {
		switch {
		case errors.Is(err, errLineTooLong):
			return nil, 0, fmt.Errorf("%w: reply for guest port %d exceeded %d bytes; the peer is not speaking the CONNECT/OK line protocol",
				ErrHandshake, guestPort, MaxHandshakeLineBytes)
		case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
			return nil, 0, HandshakeCtxErr(ctx, fmt.Errorf("%w: %w for guest port %d",
				ErrHandshake, errNoReply, guestPort))
		default:
			return nil, 0, HandshakeCtxErr(ctx, fmt.Errorf("%w: read reply for guest port %d: %w",
				ErrHandshake, guestPort, err))
		}
	}

	fields := strings.Fields(line)
	if len(fields) != 2 {
		return nil, 0, fmt.Errorf("%w: reply %q for guest port %d is not two fields (want \"OK <host-port>\")",
			ErrHandshake, line, guestPort)
	}
	if fields[0] != "OK" {
		return nil, 0, fmt.Errorf("%w: reply %q for guest port %d is not OK; nothing is listening in the guest",
			ErrHandshake, line, guestPort)
	}
	hostPort, perr := parseDecimalUint32(fields[1])
	if perr != nil {
		return nil, 0, fmt.Errorf("%w: reply %q for guest port %d: host port %q is not a number",
			ErrHandshake, line, guestPort, fields[1])
	}
	// Deliberately not compared against guestPort: the reply is the host-side
	// port the muxer allocated, which the demo observed to differ by design.

	if stopWatcher() {
		return nil, 0, HandshakeCtxErr(ctx, fmt.Errorf("%w: context cancelled during handshake for guest port %d",
			ErrHandshake, guestPort))
	}

	if r.Buffered() == 0 {
		return nil, hostPort, nil
	}
	return func(c net.Conn) net.Conn { return &readerConn{Conn: c, r: r} }, hostPort, nil
}

// HandshakeCtxErr replaces a transport error with the context's own, so a
// cancelled or expired caller sees context.Canceled/DeadlineExceeded rather
// than the deadline-induced read failure it is a consequence of.
//
// ctx.Err() alone is not enough. The socket deadline is the context's own
// instant, so the read and ctx.Done fire at the same time, and Go closes Done
// on a timer goroutine slightly AFTER the deadline it reports (measured: ~200µs
// late on an idle box). A read that errors when the clock passes the deadline
// therefore routinely finds ctx.Err() still nil and would surface the raw
// *net.OpError i/o timeout, which is not errors.Is(context.DeadlineExceeded)
// and so cannot be told apart by the caller from a broken muxer.
//
// So a timeout is also checked against the deadline instant itself: once the
// clock has passed the deadline the socket was given, a timeout IS that
// deadline expiring, whatever the timer goroutine has or has not done yet. That
// decision reads the deadline rather than racing two wakeups for it, which is
// what makes the result deterministic instead of merely likely.
//
// A cancellation is still reported from ctx.Err() above, and the ctx.Done
// watcher that closes the conn covers a cancel with no deadline at all.
func HandshakeCtxErr(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("%w: %w", ErrHandshake, ctxErr)
	}
	deadline, ok := ctx.Deadline()
	if !ok || !IsTimeout(err) || time.Now().Before(deadline) {
		return err
	}
	// The deadline has been crossed, so this timeout is the context's own
	// deadline expiring: the socket was given exactly that instant and cannot
	// have timed out for any reason earlier than it. (ctx.Err() was non-nil
	// above if the timer had already fired, and returned early there.)
	return fmt.Errorf("%w: %w", ErrHandshake, context.DeadlineExceeded)
}

// IsTimeout reports whether err is a timeout, without importing a concrete
// net.OpError shape: the deadline-induced read failure is a *net.OpError whose
// Timeout() is true, and a peer that closed cleanly is EOF, which is not.
func IsTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// readLine reads one newline-terminated line, refusing to grow past
// MaxHandshakeLineBytes. The newline and a CR before it are trimmed, matching
// the demo (demo/agent-probe/vsock.go:31).
func readLine(r *bufio.Reader) (string, error) {
	var (
		buf  []byte
		read int
	)
	for {
		b, err := r.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) && read > 0 {
				return "", io.ErrUnexpectedEOF
			}
			return "", err
		}
		read++
		if b == '\n' {
			return strings.TrimRight(string(buf), "\r"), nil
		}
		if read > MaxHandshakeLineBytes {
			return "", errLineTooLong
		}
		buf = append(buf, b)
	}
}

// parseDecimalUint32 parses a bare decimal port. strconv.Atoi would also accept
// a leading sign, which the muxer never sends and which should not be treated
// as a valid port.
func parseDecimalUint32(s string) (uint32, error) {
	if s == "" {
		return 0, errors.New("empty")
	}
	var n uint64
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("not a decimal number: %q", s)
		}
		n = n*10 + uint64(c-'0')
		if n > 0xFFFFFFFF {
			return 0, fmt.Errorf("out of range: %q", s)
		}
	}
	return uint32(n), nil
}

// readerConn drains the handshake reader before falling through to the socket,
// so bytes the muxer sent in the same packet as its reply are not lost.
type readerConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *readerConn) Read(p []byte) (int, error) {
	if c.r != nil && c.r.Buffered() > 0 {
		return c.r.Read(p)
	}
	return c.Conn.Read(p)
}
