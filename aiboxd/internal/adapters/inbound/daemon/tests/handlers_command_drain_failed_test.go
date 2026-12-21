package tests

import (
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"

	"bytes"
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/adapters/outbound/runtime/kata"
)

// The WRITE-FAILURE path when Wait fails while detachRest is collecting.
//
// streamCommand's loop reaches detachRest twice: when the client's context is
// cancelled (handlers/command_exec.go:237) and when writeNDJSON fails (:263). The
// write-failure one is the reachable, deterministic one: a client that hangs up
// is only DETECTED at a write, so a test cannot schedule "the write fails while
// Wait is still outstanding" through a socket without racing the drain.
//
// detachRest used to ignore the closed `done` channel in its in-loop select
// (it cleared `waiting` and recorded NOTHING), so a command whose Wait failed
// during that collect stayed unfinished and the finish marker answered 409
// command_not_finished — the pollFinish hang, five minutes of retries.
//
// This test drives the failure through the real handler by giving it a response
// writer that fails on the SECOND record, and by withholding Wait's answer until
// after that failure is delivered. The stream's second chunk and its EOFs are
// then what detachRest collects, with `done` already closed — the branch under
// test.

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

type failOnDrainStream struct {
	inner   command.ExecStream
	release <-chan struct{}
	stdout  <-chan []byte
}

func (s *failOnDrainStream) Stdout() <-chan []byte { return s.stdout }
func (s *failOnDrainStream) Stderr() <-chan []byte { return s.inner.Stderr() }
func (s *failOnDrainStream) ContainerID() string   { return s.inner.ContainerID() }
func (s *failOnDrainStream) ExecID() string        { return s.inner.ExecID() }
func (s *failOnDrainStream) Close() error          { return s.inner.Close() }

// Wait blocks until the test releases the failure. It answers a reader failure,
// which is what the kata adapter reports when a reader dies mid-stream — the case
// whose exit code does not exist.
func (s *failOnDrainStream) Wait(ctx context.Context) (command.ExecResult, error) {
	select {
	case <-s.release:
		return command.ExecResult{}, kata.ErrStreamReadFailed
	case <-ctx.Done():
		return command.ExecResult{}, ctx.Err()
	}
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
