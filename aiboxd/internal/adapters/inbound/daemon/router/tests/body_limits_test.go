package tests

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/router"
)

// deadlineCapturingWriter records the read deadline the dispatcher sets on the
// route's connection. net/http's ResponseController finds SetReadDeadline on
// the writer itself, which is what a real *http.response exposes.
type deadlineCapturingWriter struct {
	header   http.Header
	deadline time.Time
	set      bool
}

func (w *deadlineCapturingWriter) Header() http.Header {
	if w.header == nil {
		w.header = http.Header{}
	}
	return w.header
}

func (w *deadlineCapturingWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *deadlineCapturingWriter) WriteHeader(int)             {}

func (w *deadlineCapturingWriter) SetReadDeadline(t time.Time) error {
	w.deadline = t
	w.set = true
	return nil
}

// TestRouteReadDeadlinesAreRouteScoped pins the longer body read window the fs
// routes need for a 256 MiB upload while the JSON API keeps the 30s cap. The
// global http.Server ReadTimeout is 30s; only an fs route may extend it.
func TestRouteReadDeadlinesAreRouteScoped(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request, p httpx.Params) error {
		w.WriteHeader(http.StatusOK)
		return nil
	}
	bind := func(*struct{}) httpx.HandlerFunc { return handler }
	srv := router.New([]router.Route[struct{}]{
		{Method: http.MethodGet, Pattern: "/v2/sandboxes", Bind: bind},
		{Method: http.MethodPost, Pattern: "/v2/sandboxes/sessions/{sessionID}/fs/write", Bind: bind, FS: true},
	}, &struct{}{}, testToken)

	jsonW := &deadlineCapturingWriter{}
	jsonReq := authed(httptest.NewRequest(http.MethodGet, "/v2/sandboxes", nil))
	jsonBefore := time.Now()
	srv.ServeHTTP(jsonW, jsonReq)
	jsonAfter := time.Now()
	if !jsonW.set {
		t.Fatal("JSON route never set a read deadline")
	}
	if jsonW.deadline.Before(jsonBefore.Add(30*time.Second)) ||
		jsonW.deadline.After(jsonAfter.Add(30*time.Second)) {
		t.Fatalf("JSON route read deadline offset = %v, want ~30s",
			jsonW.deadline.Sub(jsonBefore))
	}

	fsW := &deadlineCapturingWriter{}
	fsReq := authed(httptest.NewRequest(http.MethodPost,
		"/v2/sandboxes/sessions/sess_x/fs/write", nil))
	fsBefore := time.Now()
	srv.ServeHTTP(fsW, fsReq)
	fsAfter := time.Now()
	if !fsW.set {
		t.Fatal("fs route never set a read deadline")
	}
	if fsW.deadline.Before(fsBefore.Add(10*time.Minute)) ||
		fsW.deadline.After(fsAfter.Add(10*time.Minute)) {
		t.Fatalf("fs route read deadline offset = %v, want ~10m",
			fsW.deadline.Sub(fsBefore))
	}
	if !fsW.deadline.After(jsonW.deadline.Add(30 * time.Second)) {
		t.Fatalf("fs deadline %v is not well beyond the JSON deadline %v",
			fsW.deadline, jsonW.deadline)
	}
}
