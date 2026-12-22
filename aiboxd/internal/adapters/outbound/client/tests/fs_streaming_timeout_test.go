package tests

import (
	"aiboxd/internal/adapters/outbound/client"

	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// deadlineRecorder is an http.RoundTripper that records whether each request
// carried a context deadline — how http.Client enforces Timeout — and delegates
// to the real transport.
type deadlineRecorder struct {
	base http.RoundTripper
	mu   sync.Mutex
	saw  []bool
}

func (t *deadlineRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	_, has := r.Context().Deadline()
	t.mu.Lock()
	t.saw = append(t.saw, has)
	t.mu.Unlock()
	return t.base.RoundTrip(r)
}

func (t *deadlineRecorder) deadlines() []bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]bool(nil), t.saw...)
}

// newRecordingClient starts a server and returns a client whose transport
// records whether the client timeout reached each request.
func newRecordingClient(t *testing.T, h http.HandlerFunc, timeout time.Duration) (*client.Client, *deadlineRecorder) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	base := srv.Client().Transport
	if base == nil {
		base = http.DefaultTransport
	}
	rec := &deadlineRecorder{base: base}
	return client.New(srv.URL, "test-token", client.Options{
		HTTP:    &http.Client{Transport: rec},
		Timeout: timeout,
	}), rec
}

func waitForSignal(t *testing.T, sig <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-sig:
	case <-time.After(5 * time.Second):
		t.Fatal(msg)
	}
}

// TestWriteFilesIsNotCutByTheClientTimeout pins that the archive upload is a
// streaming request: the client's fixed Timeout must not be applied to it, and
// the caller's context is the only bound.
func TestWriteFilesIsNotCutByTheClientTimeout(t *testing.T) {
	uploaded := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	c, rec := newRecordingClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(uploaded)
		<-release
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{}`)
	}, 30*time.Millisecond)

	done := make(chan error, 1)
	go func() {
		done <- c.WriteFiles(context.Background(), "sess_sb-7", "/vercel/sandbox",
			[]client.File{{Name: "a.txt", Mode: 0o644, Content: []byte("x")}})
	}()
	waitForSignal(t, uploaded, "WriteFiles never delivered the archive to the daemon")
	unblock()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("WriteFiles failed under a 30ms client timeout: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WriteFiles did not finish after the daemon answered")
	}
	if got := rec.deadlines(); len(got) != 1 || got[0] {
		t.Fatalf("WriteFiles request deadlines = %v, want [false]: the streaming path must "+
			"clear the client timeout", got)
	}
}

// TestReadFileIsNotCutByTheClientTimeout pins the read route's response as a
// streaming response: the client's fixed Timeout must not be applied to it, and
// the caller's context is the only bound.
func TestReadFileIsNotCutByTheClientTimeout(t *testing.T) {
	received := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	c, rec := newRecordingClient(t, func(w http.ResponseWriter, r *http.Request) {
		close(received)
		<-release
		w.Header().Set("Content-Type", "application/octet-stream")
		io.WriteString(w, "late\n")
	}, 30*time.Millisecond)

	type result struct {
		rc  io.ReadCloser
		err error
	}
	done := make(chan result, 1)
	go func() {
		rc, err := c.ReadFile(context.Background(), "sess_sb-7", "/x", "")
		done <- result{rc: rc, err: err}
	}()
	waitForSignal(t, received, "ReadFile never reached the daemon")
	unblock()

	var res result
	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("ReadFile did not return after the daemon answered")
	}
	if res.err != nil {
		t.Fatalf("ReadFile failed under a 30ms client timeout: %v", res.err)
	}
	defer res.rc.Close()
	got, err := io.ReadAll(res.rc)
	if err != nil {
		t.Fatalf("reading the file body: %v", err)
	}
	if string(got) != "late\n" {
		t.Errorf("ReadFile body = %q, want %q", got, "late\n")
	}
	if deadlines := rec.deadlines(); len(deadlines) != 1 || deadlines[0] {
		t.Fatalf("ReadFile request deadlines = %v, want [false]: the streaming path must "+
			"clear the client timeout", deadlines)
	}
}

// deadlineContext reports DeadlineExceeded when its Done channel is closed, so
// a cancellation test keeps its deadline assertion without a wall-clock deadline.
type deadlineContext struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func newDeadlineContext() *deadlineContext {
	return &deadlineContext{Context: context.Background(), done: make(chan struct{})}
}

func (c *deadlineContext) Done() <-chan struct{} { return c.done }

func (c *deadlineContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func (c *deadlineContext) cancel() { c.once.Do(func() { close(c.done) }) }

// TestFsStreamingRequestsRespectTheCallerContext pins that clearing the fixed
// Timeout does not remove the caller's bound: a stalled daemon must still end
// the call when the caller's context expires.
func TestFsStreamingRequestsRespectTheCallerContext(t *testing.T) {
	t.Run("WriteFiles", func(t *testing.T) {
		received := make(chan struct{}, 1)
		release := make(chan struct{})
		defer close(release)
		c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case received <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-release:
			}
		})

		ctx := newDeadlineContext()
		defer ctx.cancel()
		done := make(chan error, 1)
		go func() {
			done <- c.WriteFiles(ctx, "sess_sb-7", "/vercel/sandbox",
				[]client.File{{Name: "a.txt", Mode: 0o644, Content: []byte("x")}})
		}()
		waitForSignal(t, received, "WriteFiles never reached the stalled daemon")
		ctx.cancel()

		select {
		case err := <-done:
			if err == nil {
				t.Fatal("WriteFiles reported success against a stalled daemon")
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("WriteFiles error = %v, want context.DeadlineExceeded", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("WriteFiles did not honor the expired caller context")
		}
	})

	t.Run("ReadFile", func(t *testing.T) {
		received := make(chan struct{}, 1)
		release := make(chan struct{})
		defer close(release)
		c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case received <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-release:
			}
		})

		ctx := newDeadlineContext()
		defer ctx.cancel()
		type result struct {
			rc  io.ReadCloser
			err error
		}
		done := make(chan result, 1)
		go func() {
			rc, err := c.ReadFile(ctx, "sess_sb-7", "/x", "")
			done <- result{rc: rc, err: err}
		}()
		waitForSignal(t, received, "ReadFile never reached the stalled daemon")
		ctx.cancel()

		select {
		case res := <-done:
			if res.rc != nil {
				res.rc.Close()
			}
			if res.err == nil {
				t.Fatal("ReadFile reported success against a stalled daemon")
			}
			if !errors.Is(res.err, context.DeadlineExceeded) {
				t.Errorf("ReadFile error = %v, want context.DeadlineExceeded", res.err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("ReadFile did not honor the expired caller context")
		}
	})
}
