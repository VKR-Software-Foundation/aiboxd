package daemon

import (
	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/adapters/outbound/runtime/kata"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// failAfterWriter is an http.ResponseWriter that accepts n Writes and then
// returns an error, exactly as a socket write does once the peer is gone.
type failAfterWriter struct {
	mu        sync.Mutex
	header    http.Header
	buf       bytes.Buffer
	okWrites  int
	remaining int
}

func (w *failAfterWriter) Header() http.Header { return w.header }
func (w *failAfterWriter) WriteHeader(int)     {}

func (w *failAfterWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.remaining <= 0 {
		return 0, errors.New("write: broken pipe")
	}
	w.remaining--
	n, err := w.buf.Write(p)
	w.okWrites++
	return n, err
}

func (w *failAfterWriter) Flush() {}

func (w *failAfterWriter) body() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// waitForSignal blocks until sig is closed, failing after a bound that only
// prevents a hang. A timeout here is a FAILURE, never a pass.
func waitForSignal(t *testing.T, sig <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-sig:
	case <-time.After(3 * time.Second):
		t.Fatal(msg)
	}
}

// newCommandServer starts a real HTTP server over a fresh harness. It is closed
// when the test ends.
func newCommandServer(t *testing.T) *commandServer {
	t.Helper()
	h := newHarness(t)
	ts := httptest.NewServer(h.srv)
	t.Cleanup(ts.Close)
	return &commandServer{Server: ts, h: h}
}

// running creates a ready sandbox and returns the session id the route needs.
func (cs *commandServer) running(t *testing.T, name string) string {
	t.Helper()
	return cs.h.create(t, name).Session.ID
}

// postCommand issues POST .../cmd and returns the open response. The caller must
// close it.
func (cs *commandServer) postCommand(t *testing.T, sessionID, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, cs.URL+cmdPath(sessionID), strings.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	authed(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST cmd: %v", err)
	}
	return resp
}

// readAllLines decodes a whole NDJSON body. It fails if any line is not JSON,
// because a corrupt line is a corrupt contract.
func readAllLines(t *testing.T, resp *http.Response) []logLine {
	t.Helper()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	var out []logLine
	for i, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		if line == "" {
			continue
		}
		var rec logLine
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("line %d %q: %v", i+1, line, err)
		}
		out = append(out, rec)
	}
	return out
}

// logLine is one decoded NDJSON record: either a command record or a
// {stream,data} record. Exactly one field group is set.
type logLine struct {
	Command *CommandDTO `json:"command"`
	Stream  string      `json:"stream,omitempty"`
	Data    *string     `json:"data,omitempty"`
}

// flushTrackingWriter is an http.ResponseWriter whose Flush is the only thing that
// makes text visible, which is what a buffering intermediary does.
type flushTrackingWriter struct {
	buf     bytes.Buffer
	pending string
	flushes []string
	header  http.Header
	dropped int
}

func (w *flushTrackingWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *flushTrackingWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	w.pending += string(p)
	return len(p), nil
}

func (w *flushTrackingWriter) WriteHeader(int) {}

func (w *flushTrackingWriter) Flush() {
	w.flushes = append(w.flushes, w.pending)
	w.pending = ""
}

// commandServer is a running test server plus the handles a test needs.
type commandServer struct {
	*httptest.Server
	h *harness
}

func (cs *commandServer) stopSession(t *testing.T, sessionID string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, cs.URL+"/v2/sandboxes/sessions/"+sessionID+"/stop", nil)
	if err != nil {
		t.Fatalf("build stop request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	authed(req)
	resp, err := cs.Client().Do(req)
	if err != nil {
		t.Fatalf("POST stop: %v", err)
	}
	return resp
}

// recordingStdin is the port the route writes through. It records every call so
// a test can assert what the guest would have received, and it can be told to
// accept fewer bytes than it was given.
type recordingStdin struct {
	mu      sync.Mutex
	writes  []recordedWrite
	closes  int
	partial int // when > 0, WriteStdin accepts this many bytes instead of all
	err     error
}

type recordedWrite struct {
	execID string
	data   string
}

func (w *recordingStdin) WriteStdin(_ context.Context, _ sandbox.Machine, execID string, data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes = append(w.writes, recordedWrite{execID: execID, data: string(data)})
	if w.err != nil {
		return 0, w.err
	}
	if w.partial > 0 && w.partial < len(data) {
		return w.partial, nil
	}
	return len(data), nil
}

func (w *recordingStdin) CloseStdin(_ context.Context, _ sandbox.Machine, execID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closes++
	return w.err
}

func (w *recordingStdin) snapshot() (writes []recordedWrite, closes int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]recordedWrite(nil), w.writes...), w.closes
}

// wireAgent is a command.GuestAgent that answers Exec from a function, so a test can
// observe the EXACT command the handler issued and answer the way a guest
// would. It is not the package fake: the fake's Exec returns one constant
// result, which cannot express "cat succeeds for this path and fails for that
// one".
type wireAgent struct {
	calls  []command.Command
	answer func(command.Command) command.ExecResult
}

func (a *wireAgent) WaitReady(context.Context, sandbox.Machine) error { return nil }

func (a *wireAgent) Provision(context.Context, sandbox.Machine, sandbox.GuestSpec) error { return nil }

// Resume and Sync are Provision's and the disk's siblings on the port; this
// double is about the fs routes, which never call them.
func (a *wireAgent) Resume(context.Context, sandbox.Machine, sandbox.GuestSpec) error { return nil }

func (a *wireAgent) Sync(context.Context, sandbox.Machine) error { return nil }

func (a *wireAgent) Exec(_ context.Context, _ sandbox.Machine, cmd command.Command) (command.ExecResult, error) {
	a.calls = append(a.calls, cmd)
	if a.answer == nil {
		return command.ExecResult{}, nil
	}
	return a.answer(cmd), nil
}

// readLine reads one NDJSON line from br, failing on EOF or a deadline.
func readLine(t *testing.T, br *bufio.Reader) []byte {
	t.Helper()
	line, err := br.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read NDJSON line: %v (partial %q)", err, line)
	}
	return line
}

func getRaw(t *testing.T, cs *commandServer, target string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, cs.URL+target, nil)
	if err != nil {
		t.Fatalf("GET %s: new request: %v", target, err)
	}
	authed(req)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	return resp
}

func getJSON[T any](t *testing.T, cs *commandServer, target string) T {
	t.Helper()
	resp := getRaw(t, cs, target)
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("GET %s: read: %v", target, err)
	}
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("GET %s: body %s: %v", target, raw, err)
	}
	return v
}

// newStdinHarness builds a harness with the stdin writer wired to a recorder,
// and one sandbox with one command bound to the guest keys the fake stream
// reported.
func newStdinHarness(t *testing.T) (*harness, *recordingStdin) {
	t.Helper()
	h := newHarness(t)
	w := &recordingStdin{}
	h.srv.SetStdinWriter(w, h.machines)
	h.create(t, "live")
	return h, w
}

// bindLiveCommand records a command on the `live` sandbox bound to execID. The
// sandbox id is the one the route computes from sess_live, not a literal: the
// registry key must be the same on both sides or every test would 404.
func bindLiveCommand(t *testing.T, h *harness, execID string) *command.CommandRecord {
	t.Helper()
	return bindTestCommand(t, h, "live", "cmd_1", execID)
}

// failOnDrainStreamer is the fake's streamer with a Wait that answers only when
// the test releases it, and with handshakes that locate the handler precisely:
//
//   - drainEntered is closed once the FIRST chunk has been consumed by the
//     handler. With a writer that fails on that record, consuming it is what
//     sends the handler into detachRest, so the signal means "the drain has
//     begun" without polling the registry.
//   - chunkDrained is closed once detachRest has taken a chunk of its own, i.e.
//     the handler is inside detachRest's loop with `done` still open. Failing the
//     Wait after this point is what makes the in-loop `case c, ok := <-done` the
//     arm that receives the closed channel.
type failOnDrainStreamer struct {
	inner        command.ExecStreamer
	release      <-chan struct{}
	drainEntered chan struct{}
	chunkDrained chan struct{}
}

func (s *failOnDrainStreamer) Start(ctx context.Context, m sandbox.Machine, c command.Command) (command.ExecStream, error) {
	inner, err := s.inner.Start(ctx, m, c)
	if err != nil {
		return nil, err
	}
	out := make(chan []byte)
	go func() {
		defer close(out)
		sent := 0
		for chunk := range inner.Stdout() {
			// The concatenation is not available, so the CHUNK COUNT is the
			// handshake: the handler takes chunks in order, one at a time.
			select {
			case out <- chunk:
			case <-ctx.Done():
				return
			}
			sent++
			switch sent {
			case 1:
				close(s.drainEntered)
			case 2:
				close(s.chunkDrained)
			}
		}
	}()
	return &failOnDrainStream{inner: inner, release: s.release, stdout: out}, nil
}

// streamerFunc adapts a function to command.ExecStreamer for tests that want
// one specific gated stream instead of the shared fake's script.
type streamerFunc func(context.Context, sandbox.Machine, command.Command) (command.ExecStream, error)

func (f streamerFunc) Start(ctx context.Context, m sandbox.Machine, c command.Command) (command.ExecStream, error) {
	return f(ctx, m, c)
}

// gatedStream is an ExecStream whose output channels and Wait the test drives.
// It is how the drain/shutdown tests make Wait block after EOF, block before
// EOF, or return immediately while output is still unread.
type gatedStream struct {
	stdout      chan []byte
	stderr      chan []byte
	waitRelease <-chan struct{}
	waitStarted chan struct{}
	waitOnce    sync.Once
	exitCode    int
	waitErr     error

	mu        sync.Mutex
	closes    int
	closeOnce sync.Once
	closed    chan struct{}
}

func (s *gatedStream) Stdout() <-chan []byte { return s.stdout }
func (s *gatedStream) Stderr() <-chan []byte { return s.stderr }
func (s *gatedStream) ContainerID() string   { return "ctr-gated" }
func (s *gatedStream) ExecID() string        { return "exec-gated" }

func (s *gatedStream) Wait(ctx context.Context) (command.ExecResult, error) {
	if s.waitStarted != nil {
		s.waitOnce.Do(func() { close(s.waitStarted) })
	}
	select {
	case <-s.waitRelease:
	case <-ctx.Done():
		return command.ExecResult{}, ctx.Err()
	}
	if s.waitErr != nil {
		return command.ExecResult{}, s.waitErr
	}
	return command.ExecResult{ExitCode: kernel.ExitCode(s.exitCode)}, nil
}

func (s *gatedStream) Close() error {
	s.mu.Lock()
	s.closes++
	s.mu.Unlock()
	if s.closed != nil {
		s.closeOnce.Do(func() { close(s.closed) })
	}
	return nil
}

func (s *gatedStream) closeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closes
}

// wireStreamer replaces the harness's command streamer with streamer, keeping
// the rest of the wiring (repo, machines, locks, runtime) the same.
func (h *harness) wireStreamer(streamer command.ExecStreamer) {
	deps := command.Deps{
		Deps: sandbox.Deps{
			Runtime:   h.runtime,
			Network:   fake.NewNetwork(h.rec),
			Artifacts: h.artifacts,
			IDs:       fake.NewIDs(),
			Machines:  h.machines,
			Locks:     h.locks,
			Sandboxes: h.repo,
		},
		Control: h.agent,
		Stream:  streamer,
	}
	deps.GuestAgent = deps.Control
	h.srv.SetCommandRunner(command.NewRunCommand(deps, h.repo))
}

type failOnDrainStream struct {
	inner   command.ExecStream
	release <-chan struct{}
	stdout  <-chan []byte
}

func (s *failOnDrainStream) Stdout() <-chan []byte { return s.stdout }
func (s *failOnDrainStream) Stderr() <-chan []byte { return s.inner.Stderr() }

func (s *failOnDrainStream) ContainerID() string { return s.inner.ContainerID() }
func (s *failOnDrainStream) ExecID() string      { return s.inner.ExecID() }

func (s *failOnDrainStream) Close() error { return s.inner.Close() }

func (s *failOnDrainStream) Wait(ctx context.Context) (command.ExecResult, error) {
	select {
	case <-s.release:
		return command.ExecResult{}, kata.ErrStreamReadFailed
	case <-ctx.Done():
		return command.ExecResult{}, ctx.Err()
	}
}
