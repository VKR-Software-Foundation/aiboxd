package daemon

import (
	"math/rand"
	"net/http"
	"testing"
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
