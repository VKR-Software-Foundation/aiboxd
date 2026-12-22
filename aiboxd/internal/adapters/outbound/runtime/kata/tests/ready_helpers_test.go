package tests

import (
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/adapters/outbound/runtime/kata/transport"
	"aiboxd/internal/domain/sandbox/ports"
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/containerd/ttrpc"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// refusal is the muxer's no-guest-listener refusal, shaped exactly like the one
// the bug produced: it wraps transport.ErrHandshake, so the classification a
// caller branches on is exercised rather than imitated.
func refusal(port uint32) error {
	return fmt.Errorf("%w: %w for guest port %d", transport.ErrHandshake,
		errors.New("muxer closed the connection without replying"), port)
}

// scriptedDial answers a scripted sequence of errors, repeating the last one
// forever. A nil step means "the agent answers from here on": the dial actually
// succeeds through the REAL transport against a real muxer serving a real health
// service, so the retry decision is the only thing scripted.
type scriptedDial struct {
	// okPath is the socket a successful step dials. It is a genuine muxer.
	okPath string
	mu     sync.Mutex
	steps  []error
	calls  int
}

func (s *scriptedDial) dial(ctx context.Context, m ports.Machine) (*transport.Client, error) {
	s.mu.Lock()
	s.calls++
	var step error
	haveStep := len(s.steps) > 0
	if haveStep {
		step = s.steps[0]
		if len(s.steps) > 1 {
			s.steps = s.steps[1:]
		}
	}
	s.mu.Unlock()

	if !haveStep || step == nil {
		return transport.NewVsock(ctx, s.okPath, agentTestGuestPort)
	}
	return nil, step
}

func (s *scriptedDial) attempts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// refusalScript is the always-refused dial, the shape of "the agent never came
// up". It counts attempts so an expiry error's count can be checked against the
// real number.
func refusalScript() *scriptedDial {
	return &scriptedDial{steps: []error{refusal(agentTestGuestPort)}}
}

// virtualClock is the injected Agent.clock. Advancing is explicit: the sleeper
// moves it, so no test depends on elapsed wall-clock to observe a delay.
type virtualClock struct {
	mu    sync.Mutex
	t     time.Time
	slept []time.Duration
	// onSleep runs after each Advance, and is how the ctx-expiry test injects a
	// cancellation between two attempts.
	onSleep func()
}

func newVirtualClock() *virtualClock {
	// Seeded at the real instant, because WaitReady measures elapsed time
	// against the moment the call began (time.Now()), not against the clock
	// itself: a virtual time in the past would report a negative elapsed and
	// never reach the budget.
	return &virtualClock{t: time.Now()}
}

func (c *virtualClock) Sleep(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.slept = append(c.slept, d)
	hook := c.onSleep
	c.mu.Unlock()
	if hook != nil {
		hook()
	}
}

// Since is advanced by the injected sleeps, so a budget is exhausted on the
// virtual clock without any real wait.
func (c *virtualClock) Since(start time.Time) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t.Sub(start)
}

func (c *virtualClock) delays() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.slept...)
}

// startAgentMuxerWithHealth is startAgentMuxer with a caller-supplied health
// service. It exists because the shared helper registers a SERVING health
// service unconditionally, and the health-retry test needs one that fails first
// — while still being a REAL ttrpc service on a REAL connection.
func startAgentMuxerWithHealth(t *testing.T, svc agentgrpc.AgentServiceService, h agentgrpc.HealthService) (string, func() int) {
	t.Helper()
	udsPath := filepath.Join(t.TempDir(), "fc.sock")
	ln, err := net.Listen("unix", udsPath)
	if err != nil {
		t.Fatalf("listen %s: %v", udsPath, err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var (
		mu   sync.Mutex
		seen int
	)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			seen++
			mu.Unlock()
			go serveHandshakeThenTTRPCHealth(conn, svc, h)
		}
	}()
	return udsPath, func() int {
		mu.Lock()
		defer mu.Unlock()
		return seen
	}
}

// serveHandshakeThenTTRPCHealth is serveHandshakeThenTTRPC with a caller-supplied
// health service registered instead of the always-serving one.
func serveHandshakeThenTTRPCHealth(conn net.Conn, svc agentgrpc.AgentServiceService, h agentgrpc.HealthService) {
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	var line []byte
	buf := make([]byte, 1)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			line = append(line, buf[0])
			if buf[0] == '\n' {
				break
			}
		}
		if err != nil {
			_ = conn.Close()
			return
		}
	}
	_ = conn.SetReadDeadline(time.Time{})

	if !bytes.HasPrefix(line, []byte("CONNECT ")) {
		_ = conn.Close()
		return
	}
	if _, err := conn.Write([]byte(fmt.Sprintf("OK %d\n", agentTestHostPort))); err != nil {
		_ = conn.Close()
		return
	}

	srv, err := ttrpc.NewServer()
	if err != nil {
		_ = conn.Close()
		return
	}
	agentgrpc.RegisterAgentServiceService(srv, svc)
	agentgrpc.RegisterHealthService(srv, h)
	_ = srv.Serve(context.Background(), &oneConnListener{conn: conn, stop: make(chan struct{})})
}

// flakyHealth is a real grpc.Health service (registered on a real ttrpc server)
// that reports Unavailable for its first failures Checks, then SERVING.
type flakyHealth struct {
	mu       sync.Mutex
	failures int
	n        int
}

func (h *flakyHealth) Check(context.Context, *agentgrpc.CheckRequest) (*agentgrpc.HealthCheckResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.n++
	if h.n <= h.failures {
		return nil, errors.New("rpc error: code = Unavailable desc = health not serving")
	}
	return &agentgrpc.HealthCheckResponse{Status: agentgrpc.HealthCheckResponse_SERVING}, nil
}

func (h *flakyHealth) calls() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

func (h *flakyHealth) Version(context.Context, *agentgrpc.CheckRequest) (*agentgrpc.VersionCheckResponse, error) {
	return &agentgrpc.VersionCheckResponse{}, nil
}

var _ agentgrpc.HealthService = (*flakyHealth)(nil)

// gateClock is a virtual clock whose sleep call opens the muxer gate first. It
// is the deterministic stand-in for "the agent came up while we were waiting":
// the gate opens when the adapter decides to retry, never after a wall-clock
// delay, and each sleep advances virtual time so the wait budget still expires
// without any real sleep.
type gateClock struct {
	open func()
	mu   sync.Mutex
	t    time.Time
}

func newGateClock(open func()) *gateClock {
	// Seeded at the real instant because ready.Wait measures elapsed time from
	// the time.Now() at its entry; a virtual time in the past would report a
	// negative elapsed and never reach the budget.
	return &gateClock{open: open, t: time.Now()}
}

func (c *gateClock) Sleep(d time.Duration) {
	c.open()
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func (c *gateClock) Since(start time.Time) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t.Sub(start)
}

// startGatedMuxer listens on a UDS, refuses every connection UNTIL open is
// called (accepting it then immediately closing it, which is the muxer's real
// no-listener behaviour), and from then on serves the CONNECT/OK handshake plus
// stub's agent and a serving health service.
func startGatedMuxer(t *testing.T, svc agentgrpc.AgentServiceService) (string, func()) {
	t.Helper()
	udsPath := filepath.Join(t.TempDir(), "fc.sock")
	ln, err := net.Listen("unix", udsPath)
	if err != nil {
		t.Fatalf("listen %s: %v", udsPath, err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	var (
		mu   sync.Mutex
		open bool
	)
	released := make(chan struct{})
	var once sync.Once
	release := func() {
		once.Do(func() {
			mu.Lock()
			open = true
			mu.Unlock()
			close(released)
		})
	}

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			isOpen := open
			mu.Unlock()
			if !isOpen {
				// The refusal: accepted, then closed without a reply.
				_ = conn.Close()
				continue
			}
			go serveHandshakeThenTTRPC(conn, svc)
		}
	}()
	return udsPath, release
}
