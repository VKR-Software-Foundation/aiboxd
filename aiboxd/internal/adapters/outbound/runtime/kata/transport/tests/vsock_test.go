package tests

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/containerd/ttrpc"

	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/adapters/outbound/runtime/kata/transport"
)

// The muxer protocol below is transcribed from the proven demo, not from
// memory: demo/agent-probe/vsock.go:19-42 writes "CONNECT %d\n", reads one line
// with ReadString('\n'), trims "\r\n", requires the "OK " prefix and parses
// "OK %d". The guest port is 1024 (demo/agent-probe/main.go, the agent's
// DEFAULT_AGENT_VSOCK_PORT). The number in the reply is the HOST-side port
// Firecracker allocated (from 2^30 up), so the tests below deliberately reply
// with a number that is not 1024.
const (
	testGuestPort = 1024
	testHostPort  = 5300000
)

// muxer is a fake Firecracker vsock muxer: it speaks the text handshake on a
// unix socket, then hands the same connection to a real ttrpc.Server. That
// composition is the point — a test that stopped at the handshake would not
// prove that the bytes after the handshake still reach the server, and a test
// that never spoke the handshake is exactly the suite that passed while a real
// call could not.
type muxer struct {
	// handle runs once per accepted connection, after the handshake has been
	// performed by the muxer itself.
	handle func(t *testing.T, conn net.Conn)

	// rawReply, when non-nil, replaces the muxer's own handshake reply. It
	// receives the exact line the client wrote so a subtest can vary the reply
	// without re-implementing the read.
	rawReply func(written string) string

	// silent, when set, accepts the request and never answers — the realistic
	// stall where the router socket is up but no guest agent is listening.
	silent bool

	mu        sync.Mutex
	written   []string
	conns     int
	closeOnce sync.Once
	done      chan struct{}

	// requested closes once the first request line has been recorded, so
	// waitRequest can block on the event instead of polling.
	requested   chan struct{}
	requestOnce sync.Once
}

// startMuxer listens on a UDS inside t.TempDir and serves connections until the
// test ends. It returns the socket path and the muxer, so assertions can read
// the bytes the client sent.
func startMuxer(t *testing.T, handle func(t *testing.T, conn net.Conn)) (string, *muxer) {
	t.Helper()
	udsPath := filepath.Join(t.TempDir(), "fc.sock")
	ln, err := net.Listen("unix", udsPath)
	if err != nil {
		t.Fatalf("listen %s: %v", udsPath, err)
	}
	m := &muxer{handle: handle, done: make(chan struct{}), requested: make(chan struct{})}
	t.Cleanup(func() {
		_ = ln.Close()
		m.closeOnce.Do(func() { close(m.done) })
	})

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go m.serve(t, conn)
		}
	}()
	return udsPath, m
}

// serve performs the muxer side of the handshake, records the exact bytes, and
// then either hands the conn to handle — in which case handle owns closing it —
// or closes it.
func (m *muxer) serve(t *testing.T, conn net.Conn) {
	handedOff := false
	defer func() {
		if !handedOff {
			_ = conn.Close()
		}
	}()

	m.mu.Lock()
	m.conns++
	m.mu.Unlock()

	// Read the request line byte by byte so the recorded value is exactly what
	// arrived, with no pre-buffering past the newline: anything the muxer
	// over-reads would be ttrpc bytes it swallowed.
	var line []byte
	buf := make([]byte, 1)
	deadline := time.Now().Add(5 * time.Second)
	_ = conn.SetReadDeadline(deadline)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			line = append(line, buf[0])
			if buf[0] == '\n' {
				break
			}
		}
		if err != nil {
			return
		}
	}
	_ = conn.SetReadDeadline(time.Time{})

	m.mu.Lock()
	m.written = append(m.written, string(line))
	silent := m.silent
	m.mu.Unlock()
	m.requestOnce.Do(func() { close(m.requested) })

	if silent {
		// Hold the connection open without answering; the test's cleanup ends
		// it.
		<-m.done
		return
	}

	if m.handle == nil {
		// No service: answer the handshake and hold the conn open, as the real
		// muxer does once the guest listener accepted. The client under test
		// only needs the reply.
		if m.rawReply == nil {
			_, _ = conn.Write([]byte("OK 5300000\n"))
		} else {
			_, _ = conn.Write([]byte(m.rawReply(string(line))))
		}
		<-m.done
		return
	}
	if m.rawReply == nil {
		// The real muxer answers with a host-side port it chose, never the
		// guest port the client asked for.
		if _, err := conn.Write([]byte("OK 5300000\n")); err != nil {
			return
		}
	} else {
		if _, err := conn.Write([]byte(m.rawReply(string(line)))); err != nil {
			return
		}
	}
	m.handle(t, conn)
	handedOff = true
}

// requests returns the exact lines the client wrote, in order.
func (m *muxer) requests() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.written))
	copy(out, m.written)
	return out
}

// waitRequest blocks until the muxer has recorded at least one request line.
func (m *muxer) waitRequest(t *testing.T) string {
	t.Helper()
	select {
	case <-m.requested:
	case <-time.After(5 * time.Second):
		t.Fatal("the muxer never received a request line")
	}
	return m.requests()[0]
}

// serveTTRPCOn hands conn to a real ttrpc.Server with the health service
// registered, so the client's later Call travels over the SAME connection the
// handshake was performed on.
func serveTTRPCOn(t *testing.T, conn net.Conn, svc agentgrpc.HealthService) {
	t.Helper()
	srv, err := ttrpc.NewServer()
	if err != nil {
		t.Errorf("ttrpc.NewServer: %v", err)
		return
	}
	agentgrpc.RegisterHealthService(srv, svc)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		// A single-connection listener: Serve accepts the one conn the muxer
		// already accepted and serves it in place.
		_ = srv.Serve(ctx, &singleConnListener{conn: conn, stop: make(chan struct{})})
	}()
	t.Cleanup(func() {
		cancel()
		_ = srv.Shutdown(context.Background())
		<-done
	})
}

// singleConnListener yields exactly one already-accepted connection, then
// blocks until the server is shut down, so ttrpc.Serve handles that one stream
// without a second socket being created.
type singleConnListener struct {
	conn net.Conn
	once bool
	stop chan struct{}
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	if !l.once {
		l.once = true
		return l.conn, nil
	}
	<-l.stop
	return nil, net.ErrClosed
}

func (l *singleConnListener) Close() error {
	select {
	case <-l.stop:
	default:
		close(l.stop)
	}
	return nil
}

func (l *singleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

type testAddr string

func (a testAddr) Network() string { return "test" }
func (a testAddr) String() string  { return string(a) }

// deadlineReadConn accepts every write and blocks reads until the connection's
// deadline expires, so the read-timeout path cannot race the CONNECT write.
type deadlineReadConn struct {
	mu        sync.Mutex
	deadline  time.Time
	closed    chan struct{}
	closeOnce sync.Once
}

func newDeadlineReadConn() *deadlineReadConn {
	return &deadlineReadConn{closed: make(chan struct{})}
}

func (c *deadlineReadConn) Read([]byte) (int, error) {
	c.mu.Lock()
	deadline := c.deadline
	c.mu.Unlock()
	if deadline.IsZero() {
		<-c.closed
		return 0, io.EOF
	}
	wait := time.Until(deadline)
	if wait <= 0 {
		return 0, &net.OpError{Op: "read", Net: "test", Err: os.ErrDeadlineExceeded}
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-c.closed:
		return 0, io.EOF
	case <-timer.C:
		return 0, &net.OpError{Op: "read", Net: "test", Err: os.ErrDeadlineExceeded}
	}
}

func (c *deadlineReadConn) Write(p []byte) (int, error) { return len(p), nil }

func (c *deadlineReadConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return nil
}

func (c *deadlineReadConn) LocalAddr() net.Addr  { return testAddr("local") }
func (c *deadlineReadConn) RemoteAddr() net.Addr { return testAddr("remote") }

func (c *deadlineReadConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return nil
}

func (c *deadlineReadConn) SetReadDeadline(t time.Time) error { return c.SetDeadline(t) }
func (c *deadlineReadConn) SetWriteDeadline(time.Time) error  { return nil }

// pastDeadlineCtx reports a deadline that has already passed while its Done
// channel stays open, matching the window where the socket deadline fires
// before the context timer goroutine closes Done and sets Err.
type pastDeadlineCtx struct {
	deadline time.Time
}

func (c pastDeadlineCtx) Deadline() (time.Time, bool) { return c.deadline, true }
func (pastDeadlineCtx) Done() <-chan struct{}         { return nil }
func (pastDeadlineCtx) Err() error                    { return nil }
func (pastDeadlineCtx) Value(any) any                 { return nil }

// writeFailConn fails every Write with err regardless of scheduling, so the
// write-error branch of Handshake is always taken.
type writeFailConn struct {
	net.Conn
	err error
}

func (c *writeFailConn) Write([]byte) (int, error) { return 0, c.err }

// cancelOnReadConn cancels the handshake context inside Read before returning
// an OK reply line, reproducing a cancellation that lands concurrently with the
// reply arriving.
type cancelOnReadConn struct {
	cancel    context.CancelFunc
	reply     []byte
	mu        sync.Mutex
	sent      bool
	closed    bool
	closedCh  chan struct{}
	closeOnce sync.Once
}

func newCancelOnReadConn(cancel context.CancelFunc) *cancelOnReadConn {
	return &cancelOnReadConn{
		cancel:   cancel,
		reply:    []byte("OK 5300000\n"),
		closedCh: make(chan struct{}),
	}
}

func (c *cancelOnReadConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	if !c.sent {
		c.sent = true
		reply := c.reply
		c.mu.Unlock()
		c.cancel()
		return copy(p, reply), nil
	}
	c.mu.Unlock()
	<-c.closedCh
	return 0, io.EOF
}

func (c *cancelOnReadConn) Write(p []byte) (int, error) { return len(p), nil }

func (c *cancelOnReadConn) Close() error {
	c.closeOnce.Do(func() { close(c.closedCh) })
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return nil
}

func (c *cancelOnReadConn) wasClosed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *cancelOnReadConn) LocalAddr() net.Addr  { return testAddr("local") }
func (c *cancelOnReadConn) RemoteAddr() net.Addr { return testAddr("remote") }

func (c *cancelOnReadConn) SetDeadline(time.Time) error      { return nil }
func (c *cancelOnReadConn) SetReadDeadline(time.Time) error  { return nil }
func (c *cancelOnReadConn) SetWriteDeadline(time.Time) error { return nil }

// TestHandshakeFailsWhenTheContextCancelsDuringTheReply: a cancellation that
// lands before the OK line is consumed must not return success over a socket
// the ctx watcher closed (or is about to close).
func TestHandshakeFailsWhenTheContextCancelsDuringTheReply(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn := newCancelOnReadConn(cancel)

	wrap, port, err := transport.Handshake(ctx, conn, testGuestPort)
	if err == nil {
		t.Fatal("Handshake returned success although the context was cancelled while reading the reply")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want it to wrap context.Canceled", err)
	}
	if !errors.Is(err, transport.ErrHandshake) {
		t.Fatalf("err = %v, want it to wrap transport.ErrHandshake", err)
	}
	if wrap != nil || port != 0 {
		t.Fatalf("Handshake returned wrap=%v port=%d alongside an error", wrap != nil, port)
	}
	if !conn.wasClosed() {
		t.Fatal("the context watcher did not close the connection")
	}
}

// TestNewVsockSendsConnectWithTheGuestPort pins the exact wire bytes. The
// muxer parses the line as text, so a missing "\n" or a wrong port is not a
// formatting nit: Firecracker would read the ttrpc framing that follows as part
// of its CONNECT line.
func TestNewVsockSendsConnectWithTheGuestPort(t *testing.T) {
	udsPath, mux := startMuxer(t, func(t *testing.T, conn net.Conn) {
		// Drain whatever follows the handshake until the client closes, so
		// the server side does not block the client on a full socket buffer.
		go func() {
			b := make([]byte, 512)
			for {
				if _, err := conn.Read(b); err != nil {
					return
				}
			}
		}()
	})

	c, err := transport.NewVsock(context.Background(), udsPath, testGuestPort)
	if err != nil {
		t.Fatalf("NewVsock: %v", err)
	}
	defer c.Close()

	got := mux.waitRequest(t)
	if want := "CONNECT 1024\n"; got != want {
		t.Fatalf("muxer received %q, want the exact bytes %q", got, want)
	}
}

// TestNewVsockAcceptsARepliedHostPortThatDiffersFromTheGuestPort is the
// confusion guard. Firecracker answers with the host-side port it allocated
// (2^30 and up), never with the guest port asked for, so a client that
// compared the two would work only against a fake that echoed the request.
func TestNewVsockAcceptsARepliedHostPortThatDiffersFromTheGuestPort(t *testing.T) {
	udsPath, mux := startMuxer(t, func(t *testing.T, conn net.Conn) {
		serveTTRPCOn(t, conn, &fakeHealth{
			onCheck: func(_ context.Context, req *agentgrpc.CheckRequest) (*agentgrpc.HealthCheckResponse, error) {
				return &agentgrpc.HealthCheckResponse{Status: agentgrpc.HealthCheckResponse_SERVING}, nil
			},
		})
	})
	// Reply with a port far from the guest port, exactly as the demo observed.
	mux.rawReply = func(string) string { return "OK 5300000\n" }

	c, err := transport.NewVsock(context.Background(), udsPath, testGuestPort)
	if err != nil {
		t.Fatalf("NewVsock rejected a differing host port: %v", err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var resp agentgrpc.HealthCheckResponse
	if err := c.Call(ctx, "grpc.Health", "Check", &agentgrpc.CheckRequest{Service: "grpc.Health"}, &resp); err != nil {
		t.Fatalf("Call after a differing host port: %v", err)
	}
	if resp.Status != agentgrpc.HealthCheckResponse_SERVING {
		t.Fatalf("status = %v, want SERVING", resp.Status)
	}
	if mux.waitRequest(t) != "CONNECT 1024\n" {
		t.Fatal("client did not send the expected CONNECT line")
	}
}

// TestNewVsockRejectsANonOKReply covers the muxer's actual refusal: it closes
// the socket when nothing listens in the guest, but a proxy may answer ERR. No
// client may be returned, and the error must be the named one so a caller can
// distinguish "not listening yet" from a broken handshake.
func TestNewVsockRejectsANonOKReply(t *testing.T) {
	udsPath, mux := startMuxer(t, nil)
	mux.rawReply = func(string) string { return "ERR nope\n" }

	c, err := transport.NewVsock(context.Background(), udsPath, testGuestPort)
	if err == nil {
		if c != nil {
			_ = c.Close()
		}
		t.Fatal("NewVsock accepted an ERR reply")
	}
	if c != nil {
		t.Fatal("NewVsock returned a client alongside an error")
	}
	if !errors.Is(err, transport.ErrHandshake) {
		t.Fatalf("err = %v, want it to wrap transport.ErrHandshake", err)
	}
	if !strings.Contains(err.Error(), "ERR nope") {
		t.Fatalf("err = %v, want it to quote the reply so the operator can see it", err)
	}
}

// TestNewVsockRejectsAMalformedReply covers every way a reply can be present
// but unusable. Each case is a distinct branch in the parser, and each must be
// a named error rather than a zero value silently accepted.
func TestNewVsockRejectsAMalformedReply(t *testing.T) {
	cases := []struct {
		name  string
		reply string
		// why documents the branch this case pins.
		why string
	}{
		{name: "no number", reply: "OK\n", why: "prefix matches, port is missing"},
		{name: "non-numeric", reply: "OK abc\n", why: "port is not a number"},
		{name: "two fields after OK", reply: "OK 1 2\n", why: "reply is not exactly two fields"},
		{name: "empty line", reply: "\n", why: "no reply content at all"},
		{name: "over the cap", reply: "OK " + strings.Repeat("1", transport.MaxHandshakeLineBytes) + "\n", why: "an unbounded line would let a peer grow the read forever"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			udsPath, mux := startMuxer(t, nil)
			mux.rawReply = func(string) string { return tc.reply }

			c, err := transport.NewVsock(context.Background(), udsPath, testGuestPort)
			if err == nil {
				if c != nil {
					_ = c.Close()
				}
				t.Fatalf("NewVsock accepted %q (%s)", tc.reply, tc.why)
			}
			if c != nil {
				t.Fatalf("NewVsock returned a client alongside an error for %q", tc.reply)
			}
			if !errors.Is(err, transport.ErrHandshake) {
				t.Fatalf("err = %v, want it to wrap transport.ErrHandshake (%s)", err, tc.why)
			}
		})
	}
}

// TestNewVsockErrorsWhenTheMuxerNeverReplies is the hang guard. Firecracker's
// router socket accepts a dial before any guest is listening, so a muxer that
// simply never answers is the realistic stall, and without a deadline it would
// pin the sandbox create forever.
func TestNewVsockErrorsWhenTheMuxerNeverReplies(t *testing.T) {
	// A muxer that accepts and stays silent until the test ends.
	udsPath, mux := startMuxer(t, nil)
	mux.mu.Lock()
	mux.silent = true
	mux.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	c, err := transport.NewVsock(ctx, udsPath, testGuestPort)
	elapsed := time.Since(start)

	if err == nil {
		if c != nil {
			_ = c.Close()
		}
		t.Fatal("NewVsock succeeded against a muxer that never replied")
	}
	if c != nil {
		t.Fatal("NewVsock returned a client alongside an error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
	// Generous, but it proves the deadline was honoured rather than the
	// handshake merely being fast.
	if elapsed > 5*time.Second {
		t.Fatalf("NewVsock took %v; the deadline was not honoured", elapsed)
	}
}

// TestHandshakeReturnsTheContextErrorWhenTheContextExpires pins the identity of
// the error a bounded handshake returns, independently of the vsock dial: it
// drives handshake directly on a connection whose write succeeds and whose read
// returns the deadline timeout.
//
// The socket deadline and the context deadline fall on the same instant, and Go
// closes ctx.Done on a timer goroutine a little AFTER the deadline it reports
// (measured ~200µs on an idle box). The deadline-induced read error therefore
// routinely arrives while ctx.Err() is still nil, so an implementation that
// rewrites only on a non-nil ctx.Err() returns the raw *net.OpError i/o timeout
// instead of the caller's own error. pastDeadlineCtx holds Done open and leaves
// Err nil to reproduce that window deterministically, and the assertion is on
// the identity, via errors.Is, because a caller has to be able to tell an
// expired bound from a broken muxer.
func TestHandshakeReturnsTheContextErrorWhenTheContextExpires(t *testing.T) {
	conn := newDeadlineReadConn()
	t.Cleanup(func() { _ = conn.Close() })
	ctx := pastDeadlineCtx{deadline: time.Now().Add(-time.Second)}

	_, _, err := transport.Handshake(ctx, conn, testGuestPort)

	if err == nil {
		t.Fatal("handshake on a silent peer succeeded")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want it to wrap context.DeadlineExceeded; a caller cannot distinguish an expired bound from a broken muxer", err)
	}
	if !errors.Is(err, transport.ErrHandshake) {
		t.Fatalf("err = %v, want it to wrap transport.ErrHandshake too", err)
	}
}

// TestHandshakeReportsAWriteFailure drives the write-error branch of Handshake
// with a connection whose Write always fails, so the branch is covered on every
// run rather than only when the deadline happens to beat the write.
func TestHandshakeReportsAWriteFailure(t *testing.T) {
	t.Run("live context returns the write error", func(t *testing.T) {
		conn := &writeFailConn{Conn: newDeadlineReadConn(), err: io.ErrClosedPipe}
		t.Cleanup(func() { _ = conn.Close() })

		_, _, err := transport.Handshake(context.Background(), conn, testGuestPort)
		if err == nil {
			t.Fatal("Handshake with a failing Write = nil, want the write error")
		}
		if !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("err = %v, want it to wrap io.ErrClosedPipe", err)
		}
		if !strings.Contains(err.Error(), "write CONNECT 1024") {
			t.Fatalf("err = %v, want it to name the CONNECT write", err)
		}
	})

	t.Run("cancelled context returns the context error", func(t *testing.T) {
		conn := &writeFailConn{Conn: newDeadlineReadConn(), err: io.ErrClosedPipe}
		t.Cleanup(func() { _ = conn.Close() })

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, _, err := transport.Handshake(ctx, conn, testGuestPort)
		if err == nil {
			t.Fatal("Handshake with a cancelled context and a failing Write = nil")
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want it to wrap context.Canceled", err)
		}
		if !errors.Is(err, transport.ErrHandshake) {
			t.Fatalf("err = %v, want it to wrap transport.ErrHandshake", err)
		}
	})
}

// TestHandshakeWithNoContextDeadlineStillTimesOut is the no-binding guard: the
// hang this handshake exists to prevent is the one with no caller deadline at
// all, which is what a context.Background() caller gets. It must end on the
// package's own budget, with an error, rather than park on the read forever.
func TestHandshakeWithNoContextDeadlineStillTimesOut(t *testing.T) {
	if _, ok := context.Background().Deadline(); ok {
		t.Fatal("context.Background() has a deadline; this test no longer covers the unbounded path")
	}

	// Shrink the production budget so the test exercises the real branch at a
	// test-scale duration. Restored afterwards for the rest of the package.
	const budget = 150 * time.Millisecond
	orig := transport.HandshakeTimeout
	transport.HandshakeTimeout = budget
	t.Cleanup(func() { transport.HandshakeTimeout = orig })

	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	// Drain the CONNECT line, then stay silent.
	go func() {
		b := make([]byte, 256)
		_, _ = server.Read(b)
	}()

	type result struct {
		err     error
		elapsed time.Duration
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		_, _, err := transport.Handshake(context.Background(), client, testGuestPort)
		done <- result{err: err, elapsed: time.Since(start)}
	}()

	select {
	case r := <-done:
		if r.err == nil {
			t.Fatal("handshake on a silent peer with no context deadline succeeded")
		}
		if !errors.Is(r.err, transport.ErrHandshake) {
			t.Fatalf("err = %v, want it to wrap transport.ErrHandshake", r.err)
		}
		// The budget, not the peer, ended this: a handshake that returned
		// early means the read failed for some other reason and the test is
		// not covering the no-deadline path at all.
		if r.elapsed < budget/2 {
			t.Fatalf("handshake returned after %v, well before the %v budget: the budget was not the bound", r.elapsed, budget)
		}
		// No context was supplied, so this is a plain timeout, not a
		// context error: there is no caller deadline to report.
		if errors.Is(r.err, context.DeadlineExceeded) {
			t.Fatalf("err = %v; an unbounded handshake must not invent a DeadlineExceeded the caller never asked for", r.err)
		}
		if !transport.IsTimeout(r.err) {
			t.Fatalf("err = %v, want a timeout so the operator can see the muxer never answered", r.err)
		}
	case <-time.After(budget + 5*time.Second):
		t.Fatalf("handshake on a silent peer with no context deadline did not return within %v", budget+5*time.Second)
	}
}

// TestHandshakeCtxErrLeavesUnrelatedErrorsAlone keeps the rewrite narrow. The
// function exists to translate the deadline's own consequences; an error that is
// not a timeout, or a timeout that arrived before the caller's deadline, is a
// real transport fault and must reach the caller as itself, otherwise a broken
// muxer would be reported as "your context expired".
func TestHandshakeCtxErrLeavesUnrelatedErrorsAlone(t *testing.T) {
	boom := errors.New("boom")

	t.Run("non-timeout error before the deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		if got, want := transport.HandshakeCtxErr(ctx, boom), boom; got.Error() != want.Error() {
			t.Fatalf("handshakeCtxErr = %v, want the original %v", got, want)
		}
	})

	t.Run("timeout before the deadline", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		// A timeout that is not the context's: a short socket deadline of its
		// own would look like this.
		someTimeout := &net.OpError{Op: "read", Net: "unix", Err: os.ErrDeadlineExceeded}
		got := transport.HandshakeCtxErr(ctx, someTimeout)
		if errors.Is(got, context.DeadlineExceeded) {
			t.Fatalf("handshakeCtxErr = %v; a timeout well before the caller's deadline is not the caller's deadline", got)
		}
		if got != someTimeout {
			t.Fatalf("handshakeCtxErr = %v, want the original timeout unchanged", got)
		}
	})

	t.Run("no deadline at all", func(t *testing.T) {
		someTimeout := &net.OpError{Op: "read", Net: "unix", Err: os.ErrDeadlineExceeded}
		got := transport.HandshakeCtxErr(context.Background(), someTimeout)
		if errors.Is(got, context.DeadlineExceeded) {
			t.Fatalf("handshakeCtxErr = %v; an unbounded context has no deadline to report", got)
		}
	})

	t.Run("EOF is not relabelled as the deadline", func(t *testing.T) {
		// A peer that closed must not be relabelled as the caller's deadline
		// just because the caller's deadline has since passed: EOF is not a
		// timeout, so the errNoReply branch keeps its own meaning. The context
		// is deliberately NOT yet expired, so this exercises the new
		// deadline-instant check rather than the ctx.Err() branch above it.
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		got := transport.HandshakeCtxErr(ctx, io.EOF)
		if errors.Is(got, context.DeadlineExceeded) {
			t.Fatalf("handshakeCtxErr = %v; EOF was relabelled as a deadline", got)
		}
		if !errors.Is(got, io.EOF) {
			t.Fatalf("handshakeCtxErr = %v, want io.EOF preserved", got)
		}
	})
}

// TestNewVsockCallSucceedsThroughTheHandshake is the end-to-end proof the old
// suite lacked: the same connection that carried CONNECT/OK carries a real
// ttrpc Call to a real ttrpc server. It fails if the handshake is skipped (the
// server would see "CONNECT" as framing) or if the post-handshake bytes are
// lost in a buffered reader.
func TestNewVsockCallSucceedsThroughTheHandshake(t *testing.T) {
	var seenService string
	udsPath, mux := startMuxer(t, func(t *testing.T, conn net.Conn) {
		serveTTRPCOn(t, conn, &fakeHealth{
			onCheck: func(_ context.Context, req *agentgrpc.CheckRequest) (*agentgrpc.HealthCheckResponse, error) {
				seenService = req.GetService()
				return &agentgrpc.HealthCheckResponse{Status: agentgrpc.HealthCheckResponse_SERVING}, nil
			},
		})
	})

	c, err := transport.NewVsock(context.Background(), udsPath, testGuestPort)
	if err != nil {
		t.Fatalf("NewVsock: %v", err)
	}
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	req := &agentgrpc.CheckRequest{Service: "grpc.Health"}
	var resp agentgrpc.HealthCheckResponse
	if err := c.Call(ctx, "grpc.Health", "Check", req, &resp); err != nil {
		t.Fatalf("Call through the handshake: %v", err)
	}
	if seenService != "grpc.Health" {
		t.Fatalf("server decoded Service = %q, want %q", seenService, "grpc.Health")
	}
	if resp.Status != agentgrpc.HealthCheckResponse_SERVING {
		t.Fatalf("status = %v, want SERVING", resp.Status)
	}
	if got := mux.waitRequest(t); got != "CONNECT 1024\n" {
		t.Fatalf("muxer received %q, want %q", got, "CONNECT 1024\n")
	}
}

// TestNewVsockRequiresAnExistingSocket keeps the dial failure on the
// constructor, matching New: an unreachable agent must be reported while the
// sandbox is being wired, not mid-operation.
func TestNewVsockRequiresAnExistingSocket(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent.sock")
	c, err := transport.NewVsock(context.Background(), missing, testGuestPort)
	if err == nil {
		if c != nil {
			_ = c.Close()
		}
		t.Fatal("NewVsock on a non-existent path = nil error, want a dial failure")
	}
	if c != nil {
		t.Fatal("NewVsock returned a client alongside an error")
	}
	if !errors.Is(err, transport.ErrDial) {
		t.Fatalf("err = %v, want it to wrap transport.ErrDial", err)
	}
	if !strings.Contains(err.Error(), missing) {
		t.Fatalf("err = %v, want it to name the path", err)
	}
}

// TestNewVsockRejectsAnEmptySocketPath matches New's guard, so a caller that
// forgot to thread the machine's path through gets a clear error rather than a
// dial to "".
func TestNewVsockRejectsAnEmptySocketPath(t *testing.T) {
	c, err := transport.NewVsock(context.Background(), "", testGuestPort)
	if err == nil {
		if c != nil {
			_ = c.Close()
		}
		t.Fatal("NewVsock with an empty path = nil error")
	}
	if c != nil {
		t.Fatal("NewVsock returned a client alongside an error")
	}
	if !errors.Is(err, transport.ErrDial) {
		t.Fatalf("err = %v, want it to wrap transport.ErrDial", err)
	}
}
