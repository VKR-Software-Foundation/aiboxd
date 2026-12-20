package guest

import (
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"aiboxd/internal/runtime/kata/transport"
	"aiboxd/internal/sandbox/ports"
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/containerd/ttrpc"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// This slice's white-box tests are split by BEHAVIOUR, not by source file: each
// file below is named for the behaviour it asserts.
// The kata adapter's tests drive the agent muxer, the provisioning sequence and
// the stream/stdin callbacks through package-private constructors
// (newTestAgent, startAgentMuxer, newVirtualClock). Those are not a public
// surface worth exporting — exporting them would make the test scaffolding part
// of the adapter's API — so the tests that need them live beside the adapter in
// package guest, grouped here by behaviour rather than by source file.
//
// Everything else about this slice is asserted from ../tests (package tests,
// black box).

// ==== from agent_test.go ====
// The suite below is deliberately built the same way as
// transport/vsock_test.go: a unix listener that speaks Firecracker's
// CONNECT/OK handshake, then hands THE SAME connection to a genuine
// ttrpc.Server serving a stub AgentService. Nothing in the adapter's path is
// faked — handshake, ttrpc framing, protobuf encoding, adapter logic and the
// generated stubs are all real, so a test that passes has exercised them
// together rather than mocking the seam that was broken.

// WaitReady's retry loop: health-check retries, the budget and attempt report, context errors, the growing capped backoff, and no retry from Provision.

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

func (c *virtualClock) sleep(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.slept = append(c.slept, d)
	hook := c.onSleep
	c.mu.Unlock()
	if hook != nil {
		hook()
	}
}

// since is advanced by the injected sleeps, so a budget is exhausted on the
// virtual clock without any real wait.
func (c *virtualClock) since(start time.Time) time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t.Sub(start)
}

func (c *virtualClock) delays() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.slept...)
}

// TestWaitReadyRetriesUntilTheAgentAnswers is the regression for the observed
// failure: the muxer refuses four times (no guest listener yet) and answers on
// the fifth attempt. WaitReady must return nil, and the attempt count must be
// observable — five dials, not one.
//
// MUTATION: restore the single attempt (return the first dial error) → fails on
// the FIRST refusal, which is precisely the shipped bug.
func TestWaitReadyRetriesUntilTheAgentAnswers(t *testing.T) {
	// A real muxer is the fifth-attempt destination: the scripted dial refuses
	// four times and then dials it for real, so the success half is a genuine
	// handshake and health Check rather than an assertion about a nil client.
	stub := newTestAgent()
	okPath, _ := startAgentMuxer(t, stub)

	script := &scriptedDial{
		okPath: okPath,
		steps: []error{
			refusal(agentTestGuestPort),
			refusal(agentTestGuestPort),
			refusal(agentTestGuestPort),
			refusal(agentTestGuestPort),
			nil,
		},
	}
	a := NewAgent(agentTestGuestPort)
	a.dialFn = script.dial
	clock := newVirtualClock()
	a.clock = clock
	m := &testMachine{vsockPath: "/nonexistent/fc.sock"}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := a.WaitReady(ctx, m); err != nil {
		t.Fatalf("WaitReady = %v, want nil: the agent answered on attempt 5, and the four refusals "+
			"are the muxer having no guest listener YET (the shipped bug returned the first one)", err)
	}
	if got := script.attempts(); got != 5 {
		t.Fatalf("dial attempts = %d, want 5 (refused ×4, then answered); one attempt is the bug", got)
	}
	if got := len(clock.delays()); got != 4 {
		t.Fatalf("slept %d times, want 4 (between the five attempts); a retry that does not back off "+
			"is a busy loop", got)
	}
}

// TestWaitReadyRetriesTheHealthCheck pins that the retry covers the WHOLE
// attempt, not just the dial. The connection can succeed while grpc.Health does
// not serve yet — the agent accepts vsock before its health service answers —
// which is one of the transitories the fix must swallow.
//
// MUTATION: retry only the dial and return the first Check error → red.
func TestWaitReadyRetriesTheHealthCheck(t *testing.T) {
	stub := newTestAgent()
	// A real muxer, a real ttrpc server, and a real health service that answers
	// Unavailable twice. The dial therefore always succeeds and the retry can
	// only come from the health step.
	failing := &flakyHealth{failures: 2}
	path, accepted := startAgentMuxerWithHealth(t, stub, failing)

	a := NewAgent(agentTestGuestPort)
	a.WaitBudget = 5 * time.Second
	a.clock = &virtualClock{t: time.Now()}
	m := &testMachine{vsockPath: path}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := a.WaitReady(ctx, m); err != nil {
		t.Fatalf("WaitReady = %v, want nil: the health service answered on the third attempt", err)
	}
	if got := failing.calls(); got != 3 {
		t.Fatalf("health checks = %d, want 3 (unavailable, unavailable, serving)", got)
	}
	if got := accepted(); got != 3 {
		t.Fatalf("muxer accepted %d connections, want 3: each attempt is a fresh dial, handshake and "+
			"health check", got)
	}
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

// TestWaitReadyReportsTheBudgetAndAttemptsOnExpiry covers the operator-facing
// half of the fix. An expiry must state HOW LONG it waited, HOW MANY attempts it
// made and WHAT the last underlying failure was; without all three, "the agent
// never came up" and "the agent came up after we gave up" print the same string
// and the next person needs a repro to tell them apart.
//
// The budget is exhausted on the VIRTUAL clock, so this test costs no real time.
//
// MUTATION: return the first dial error unchanged (no budget, no count) → red.
func TestWaitReadyReportsTheBudgetAndAttemptsOnExpiry(t *testing.T) {
	script := refusalScript()
	clock := newVirtualClock()
	a := NewAgent(agentTestGuestPort)
	a.dialFn = script.dial
	a.clock = clock
	a.WaitBudget = 200 * time.Millisecond
	m := &testMachine{vsockPath: "/nonexistent/fc.sock"}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := a.WaitReady(ctx, m)
	if err == nil {
		t.Fatal("WaitReady = nil, want an expiry error when every attempt is refused")
	}

	msg := err.Error()
	for _, want := range []string{
		"200ms", // how long it waited
		fmt.Sprintf("%d attempts", script.attempts()),  // how many it made
		"muxer closed the connection without replying", // the last underlying refusal
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("err = %q, want it to contain %q", msg, want)
		}
	}
	if !errors.Is(err, transport.ErrHandshake) {
		t.Errorf("err = %v, want it to keep wrapping transport.ErrHandshake so the caller can "+
			"still classify the failure", err)
	}
	if got := script.attempts(); got < 2 {
		t.Fatalf("attempts = %d, want at least 2: a budget that expires after one attempt is not "+
			"waiting, and the reported count would be a fiction", got)
	}
}

// TestWaitReadyReturnsTheContextErrorWhenCancelled pins that the caller's ctx
// decides, and that its error — not the dial's — is what comes back. Reporting a
// dial failure for a caller's own cancellation tells an operator the guest
// refused when in fact the caller gave up.
//
// MUTATION: retry past cancellation (drop the ctx check) → the call runs to the
// 1s budget and returns the refusal → red on both error and elapsed time.
func TestWaitReadyReturnsTheContextErrorWhenCancelled(t *testing.T) {
	script := refusalScript()
	a := NewAgent(agentTestGuestPort)
	a.dialFn = script.dial
	// A real, short sleep: the call must NOT reach it, so it never costs time.
	a.clock = realClock{}
	// A budget far longer than the assertion below: only ctx can end this call.
	a.WaitBudget = time.Hour
	m := &testMachine{vsockPath: "/nonexistent/fc.sock"}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- a.WaitReady(ctx, m) }()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled; the dial error here makes a caller's own "+
				"cancel look like a guest refusal", err)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Fatalf("WaitReady took %v to notice a cancelled context", elapsed)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitReady did not return after the context was cancelled; it retried past the caller's own bound")
	}
	if got := script.attempts(); got != 0 {
		t.Fatalf("dial attempts = %d on an already-cancelled ctx, want 0", got)
	}
}

// TestWaitReadyStopsWhenTheContextExpiresBetweenAttempts is the harder half of
// the same rule: the deadline is reached BETWEEN two attempts, while the budget
// is still open. The cancellation is injected from the clock, so the test is
// deterministic and immediate — the expired ctx must end the retry at that
// point, with the context's error.
//
// MUTATION: check ctx only before the first attempt, or sleep without watching
// ctx → red (it keeps dialling and returns the refusal).
func TestWaitReadyStopsWhenTheContextExpiresBetweenAttempts(t *testing.T) {
	script := refusalScript()
	clock := newVirtualClock()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var mu sync.Mutex
	attemptsAtCancel := -1
	clock.onSleep = func() {
		mu.Lock()
		mu.Unlock()
		if script.attempts() >= 2 {
			attemptsAtCancel = script.attempts()
			cancel()
		}
	}

	a := NewAgent(agentTestGuestPort)
	a.dialFn = script.dial
	a.clock = clock
	a.WaitBudget = time.Hour
	m := &testMachine{vsockPath: "/nonexistent/fc.sock"}

	err := a.WaitReady(ctx, m)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled: the budget was still open, so only ctx can have "+
			"ended this call", err)
	}
	mu.Lock()
	want := attemptsAtCancel
	mu.Unlock()
	if want < 0 {
		t.Fatal("the cancellation was never injected; the test cannot assert anything")
	}
	if got := script.attempts(); got != want {
		t.Fatalf("dial attempts = %d, want %d: WaitReady dialled again after ctx was done", got, want)
	}
}

// TestWaitReadyBackoffGrowsAndIsCapped asserts the delay SEQUENCE, recorded as
// values through the injected clock. Backoff must start short (a healthy agent
// answers in tens of ms) and grow to a cap, so a seconds-long budget becomes a
// bounded number of dials instead of a busy loop or a multi-second final sleep.
//
// MUTATION: a fixed initial delay → red (no growth). A doubling delay with no
// cap → red (the cap assertion).
func TestWaitReadyBackoffGrowsAndIsCapped(t *testing.T) {
	script := refusalScript()
	clock := newVirtualClock()
	a := NewAgent(agentTestGuestPort)
	a.dialFn = script.dial
	a.clock = clock
	a.WaitBudget = 2 * time.Second
	m := &testMachine{vsockPath: "/nonexistent/fc.sock"}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = a.WaitReady(ctx, m)

	got := clock.delays()
	if len(got) < 4 {
		t.Fatalf("delays = %v (%d of them), want at least 4 over a 2s budget", got, len(got))
	}
	if got[0] != waitReadyInitialBackoff {
		t.Errorf("first delay = %v, want the short initial %v; a longer first delay misses an agent "+
			"that answers quickly", got[0], waitReadyInitialBackoff)
	}
	// The FINAL delay is the remainder of the budget, clamped on purpose so the
	// loop cannot oversleep it; every delay before it is the growing backoff.
	backoff := got[:len(got)-1]
	for i := 1; i < len(backoff); i++ {
		if backoff[i] < backoff[i-1] {
			t.Fatalf("delays = %v: delay %d (%v) is shorter than delay %d (%v)", got, i, backoff[i], i-1, backoff[i-1])
		}
	}
	if len(backoff) < 3 {
		t.Fatalf("delays = %v: only %d backoff sleeps before the final clamp, too few to see growth",
			got, len(backoff))
	}
	for i, d := range backoff {
		if d > waitReadyMaxBackoff {
			t.Fatalf("delay %d = %v exceeds the cap %v", i, d, waitReadyMaxBackoff)
		}
	}
	// Growth must be visible: a constant sequence would pass the non-decreasing
	// check above.
	if backoff[len(backoff)-1] == backoff[0] {
		t.Fatalf("delays = %v: every backoff delay equals the initial one; there is no growth", got)
	}
	if last := got[len(got)-1]; last > waitReadyMaxBackoff {
		t.Fatalf("final delay = %v exceeds the cap %v", last, waitReadyMaxBackoff)
	}
}

// TestProvisionDoesNotRetry pins the deliberate asymmetry. Provision is NOT
// idempotent — a second call re-sends container creation, which the guest
// refuses for duplicate ids (ports.GuestAgent.Provision, agent.go Provision doc) — so
// a provisioning failure must fail fast.
//
// MUTATION: share the retry helper between WaitReady and Provision → red (two
// dial attempts where exactly one is allowed).
func TestProvisionDoesNotRetry(t *testing.T) {
	script := refusalScript()
	a := NewAgent(agentTestGuestPort)
	a.dialFn = script.dial
	m := &testMachine{vsockPath: "/nonexistent/fc.sock", network: testAttachment()}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := a.Provision(ctx, m, testGuestSpec())
	if err == nil {
		t.Fatal("Provision = nil, want the dial failure")
	}
	if !errors.Is(err, transport.ErrHandshake) {
		t.Errorf("err = %v, want it to wrap transport.ErrHandshake", err)
	}
	if got := script.attempts(); got != 1 {
		t.Fatalf("Provision dialled %d times, want exactly 1: provisioning is not idempotent, so a "+
			"retried sequence re-creates containers the guest refuses", got)
	}
}

// ---------------------------------------------------------------------------
// Composition over the REAL transport
// ---------------------------------------------------------------------------

// TestWaitReadyRetriesThroughTheRealTransport is the composition test: the
// refusal and the success both come from a real unix socket, the real CONNECT/OK
// handshake and a real ttrpc health server — no injected dial. It proves the
// retry is at the level where the shipped failure occurred, not somewhere a
// fake dial can hide it.
//
// The muxer refuses (accepts, then closes without replying) until the test
// releases it, and the release is triggered by the refusal itself rather than by
// a sleep.
func TestWaitReadyRetriesThroughTheRealTransport(t *testing.T) {
	stub := newTestAgent()
	path, released := startGatedMuxer(t, stub)

	a := NewAgent(agentTestGuestPort)
	a.WaitBudget = 5 * time.Second
	m := &testMachine{vsockPath: path, network: testAttachment()}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Release the gate from the sleeper: the adapter has been refused (it is
	// about to sleep), so opening the gate now makes the next attempt succeed.
	a.clock = &gateClock{open: released}

	if err := a.WaitReady(ctx, m); err != nil {
		t.Fatalf("WaitReady = %v, want nil: the muxer refused at first and then served a real agent", err)
	}
}

// gateClock is a real clock whose sleep call opens the muxer gate first. It is
// the deterministic stand-in for "the agent came up while we were waiting": the
// gate opens when the adapter decides to retry, never after a wall-clock delay.
type gateClock struct{ open func() }

func (c *gateClock) sleep(d time.Duration) {
	c.open()
	time.Sleep(d)
}

func (c *gateClock) since(start time.Time) time.Duration { return time.Since(start) }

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
