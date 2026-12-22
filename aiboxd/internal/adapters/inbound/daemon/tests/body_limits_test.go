package tests

import (
	"math/rand"
	"net/http"
	"testing"

	"aiboxd/internal/adapters/inbound/daemon/router"
)

// TestFsWriteBodyOverTheJSONCapReachesTheHandler pins the fs body bound apart
// from the JSON one.
//
// POST .../fs/write carries a tar.gz, not a JSON object, and its handler owns a
// far larger bound (guestfs.MaxBody; applied while decompressing in
// guestfs.ReadTarGz). The router's small RequestBodyMaxBytes is for the
// JSON API only: if it also wrapped this route, any archive over 1 MiB would be
// cut off before the handler saw it and answered "invalid tar.gz body" for a
// body that is perfectly valid under the handler's own cap.
//
// The archive here is ~1.5 MiB of INCOMPRESSIBLE data, so its compressed size is
// well past RequestBodyMaxBytes. The request is wired end to end: a 200 with the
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
	if len(body) <= router.RequestBodyMaxBytes {
		t.Fatalf("fixture is %d B compressed, not over the %d B JSON cap; the test would not "+
			"exercise the regression", len(body), router.RequestBodyMaxBytes)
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
// routes are exempt from RequestBodyMaxBytes, so the JSON API must still refuse
// an over-cap body. Without this a blanket removal of the wrapper could pass the
// fs test above while re-opening the unbounded JSON read it was added to close.
func TestNonFsBodyOverTheJSONCapIsStillRefused(t *testing.T) {
	h := newHarness(t)

	// A valid JSON prefix with filler past the cap: the refusal is about size,
	// not malformed JSON.
	big := `{"name":"x"}` + string(make([]byte, router.RequestBodyMaxBytes))
	rec := h.post(t, "/v3/sandboxes", []byte(big))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /v3/sandboxes with a body over %d B: status = %d, want 400; body = %s",
			router.RequestBodyMaxBytes, rec.Code, rec.Body.String())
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
	for _, rt := range newHarness(t).srv.Routes() {
		if fsPatterns[rt.Pattern] {
			if !rt.IsFsRoute() {
				t.Errorf("route %s %s: IsFsRoute() = false, want true", rt.Method, rt.Pattern)
			}
			seen++
			continue
		}
		if rt.IsFsRoute() {
			t.Errorf("route %s %s: IsFsRoute() = true, want false", rt.Method, rt.Pattern)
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
		rt := router.Route[struct{}]{Method: http.MethodPost, Pattern: pattern}
		if rt.IsFsRoute() {
			t.Errorf("synthetic non-fs route %q matched IsFsRoute()", pattern)
		}
	}
}
