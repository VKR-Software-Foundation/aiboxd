package tests

import (
	"aiboxd/internal/adapters/outbound/client"

	"context"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"
)

// TestWriteFilesIsNotCutByTheClientTimeout pins that the archive upload is a
// streaming request: the client's fixed Timeout must not cut a large or slow
// upload, and the caller's context is the only bound.
func TestWriteFilesIsNotCutByTheClientTimeout(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(150 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{}`)
	})
	c.SetTimeout(30 * time.Millisecond)

	err := c.WriteFiles(context.Background(), "sess_sb-7", "/vercel/sandbox",
		[]client.File{{Name: "a.txt", Mode: 0o644, Content: []byte("x")}})
	if err != nil {
		t.Fatalf("WriteFiles failed under a 30ms client timeout against a 150ms daemon: %v", err)
	}
}

// TestReadFileIsNotCutByTheClientTimeout pins the read route's response as a
// streaming response: the client's fixed Timeout must not cut it, and the
// caller's context is the only bound.
func TestReadFileIsNotCutByTheClientTimeout(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(150 * time.Millisecond)
		w.Header().Set("Content-Type", "application/octet-stream")
		io.WriteString(w, "late\n")
	})
	c.SetTimeout(30 * time.Millisecond)

	rc, err := c.ReadFile(context.Background(), "sess_sb-7", "/x", "")
	if err != nil {
		t.Fatalf("ReadFile failed under a 30ms client timeout against a 150ms daemon: %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("reading the file body: %v", err)
	}
	if string(got) != "late\n" {
		t.Errorf("ReadFile body = %q, want %q", got, "late\n")
	}
}

// TestFsStreamingRequestsRespectTheCallerContext pins that clearing the fixed
// Timeout does not remove the caller's bound: a stalled daemon must still end
// the call when the caller's context expires.
func TestFsStreamingRequestsRespectTheCallerContext(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(300 * time.Millisecond):
		case <-r.Context().Done():
		}
	})

	t.Run("WriteFiles", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		start := time.Now()
		err := c.WriteFiles(ctx, "sess_sb-7", "/vercel/sandbox",
			[]client.File{{Name: "a.txt", Mode: 0o644, Content: []byte("x")}})
		if err == nil {
			t.Fatal("WriteFiles reported success against a stalled daemon")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("WriteFiles error = %v, want context.DeadlineExceeded", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("WriteFiles took %s to honor a 50ms context deadline", elapsed)
		}
	})

	t.Run("ReadFile", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		start := time.Now()
		rc, err := c.ReadFile(ctx, "sess_sb-7", "/x", "")
		if rc != nil {
			rc.Close()
		}
		if err == nil {
			t.Fatal("ReadFile reported success against a stalled daemon")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("ReadFile error = %v, want context.DeadlineExceeded", err)
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Errorf("ReadFile took %s to honor a 50ms context deadline", elapsed)
		}
	})
}
