package daemon

import (
	"math/rand"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestFsWriteBodyOverTheJSONCapReachesTheHandler pins the fs body bound apart
// from the JSON one.
//
// POST .../fs/write carries a tar.gz, not a JSON object, and its handler owns a
// far larger bound (guestfs.MaxBody, guestfs/write_decode.go:29; applied while
// decompressing in guestfs.ReadTarGz). The router's small requestBodyMaxBytes is for the
// JSON API only: if it also wrapped this route, any archive over 1 MiB would be
// cut off before the handler saw it and answered "invalid tar.gz body" for a
// body that is perfectly valid under the handler's own cap.
//
// The archive here is ~1.5 MiB of INCOMPRESSIBLE data, so its compressed size is
// well past requestBodyMaxBytes. The request is wired end to end: a 200 with the
// bytes delivered to the guest is only possible if the full body reached
// handleFsWrite, which a 1 MiB MaxBytesReader would prevent.
func TestFsWriteBodyOverTheJSONCapReachesTheHandler(t *testing.T) {
	h := newHarness(t)
	h.srv.SetFileSystem(h.agent, h.machines)
	sess := h.create(t, "fs-big-body").Session.ID

	// Pseudo-random bytes so gzip cannot shrink them below the JSON cap.
	payload := make([]byte, 1536<<10)
	rnd := rand.New(rand.NewSource(1))
	if _, err := rnd.Read(payload); err != nil {
		t.Fatalf("build payload: %v", err)
	}
	body := buildTarGz(t, []tarEntry{
		{name: "big.bin", mode: 0o644, typ: '0', data: payload},
	})
	if len(body) <= requestBodyMaxBytes {
		t.Fatalf("fixture is %d B compressed, not over the %d B JSON cap; the test would not "+
			"exercise the regression", len(body), requestBodyMaxBytes)
	}

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "big.bin", mode: 0o644, typ: '0', data: payload},
	})

	if rec.Code != http.StatusOK {
		t.Fatalf("POST fs/write with a %d B body: status = %d, want 200; body = %s",
			len(body), rec.Code, rec.Body.String())
	}
	if n := len(h.agent.Execs()); n == 0 {
		t.Fatal("the guest saw no execs: the archive was never delivered, so the body was cut " +
			"off before the handler read it")
	}
}

// TestNonFsBodyOverTheJSONCapIsStillRefused keeps the fix local: only the fs
// routes are exempt from requestBodyMaxBytes, so the JSON API must still refuse
// an over-cap body. Without this a blanket removal of the wrapper could pass the
// fs test above while re-opening the unbounded JSON read it was added to close.
func TestNonFsBodyOverTheJSONCapIsStillRefused(t *testing.T) {
	h := newHarness(t)

	// A valid JSON prefix with filler past the cap: the refusal is about size,
	// not malformed JSON.
	big := `{"name":"x"}` + string(make([]byte, requestBodyMaxBytes))
	rec := h.post(t, "/v3/sandboxes", []byte(big))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /v3/sandboxes with a body over %d B: status = %d, want 400; body = %s",
			requestBodyMaxBytes, rec.Code, rec.Body.String())
	}
}

// TestFsRoutePredicateMatchesOnlyFsRoutes pins the fs exemption to the exact
// three guest-file-system routes. A substring test on "/fs/" would exempt any
// future route whose path happens to contain that segment, silently removing
// the JSON body cap from it.
func TestFsRoutePredicateMatchesOnlyFsRoutes(t *testing.T) {
	fsPatterns := map[string]bool{
		"/v2/sandboxes/sessions/{sessionID}/fs/write": true,
		"/v2/sandboxes/sessions/{sessionID}/fs/read":  true,
		"/v2/sandboxes/sessions/{sessionID}/fs/mkdir": true,
	}
	seen := 0
	for _, rt := range routes() {
		if fsPatterns[rt.pattern] {
			if !rt.isFsRoute() {
				t.Errorf("route %s %s: isFsRoute() = false, want true", rt.method, rt.pattern)
			}
			seen++
			continue
		}
		if rt.isFsRoute() {
			t.Errorf("route %s %s: isFsRoute() = true, want false", rt.method, rt.pattern)
		}
	}
	if seen != len(fsPatterns) {
		t.Fatalf("found %d of the %d fs routes in the table", seen, len(fsPatterns))
	}

	for _, pattern := range []string{
		"/v2/sandboxes/sessions/{sessionID}/fs/delete",
		"/v2/sandboxes/sessions/{sessionID}/nested/fs/write",
		"/v2/fs/write",
	} {
		rt := route{method: http.MethodPost, pattern: pattern}
		if rt.isFsRoute() {
			t.Errorf("synthetic non-fs route %q matched isFsRoute()", pattern)
		}
	}
}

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
	h := newHarness(t)

	jsonW := &deadlineCapturingWriter{}
	jsonReq := authed(httptest.NewRequest(http.MethodGet, "/v2/sandboxes", nil))
	jsonBefore := time.Now()
	h.srv.ServeHTTP(jsonW, jsonReq)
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
	h.srv.ServeHTTP(fsW, fsReq)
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
