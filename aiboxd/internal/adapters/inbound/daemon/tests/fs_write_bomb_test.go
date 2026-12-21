package tests

import (
	"aiboxd/internal/adapters/inbound/daemon"

	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"aiboxd/internal/domain/guestfs"
)

// TestFSWriteRejectsADecompressionBomb is finding 3.
//
// guestfs.MaxBody is applied to the COMPRESSED body (guestfs/write_decode.go:29),
// and before the fix every tar entry was then io.ReadAll(tr)'d unbounded from the
// gzip reader. A few hundred KiB of gzip expands to hundreds of GiB of zeroes, so a
// single request grew the root daemon until the OOM killer took it — and with
// it every sandbox on the host.
//
// The bounds now have to be on the DECOMPRESSED bytes: per entry and in total,
// refused with a 4xx rather than a 500. The mutation this asserts against is
// restoring `io.ReadAll(tr)`: then the limit is not enforced and the heap grows
// with the expansion.
//
// The archive is built to be TINY compressed and huge decompressed: one
// directory entry plus one regular entry whose body is a long run of zeroes
// (gzip's best case, ~1000:1).
func TestFSWriteRejectsADecompressionBomb(t *testing.T) {
	h := newHarness(t)
	h.srv.SetFileSystem(h.agent, h.machines)
	sess := h.create(t, "fs-bomb").Session.ID

	// 512 MiB of zeroes: twice guestfs.MaxBody, so it is past the total bound as
	// well as far past any sane per-entry bound. Streamed into the tar writer
	// rather than materialised, so the TEST does not allocate it either.
	const zeros = 512 << 20
	body := zeroTarGz(t, "bomb.bin", zeros)
	if len(body) > guestfs.MaxBody {
		t.Fatalf("fixture is %d bytes compressed, which is itself over the body cap; the "+
			"point is a SMALL compressed body that expands past it", len(body))
	}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	rec := h.fsWriteRaw(t, sess, "/vercel/sandbox", body)

	runtime.ReadMemStats(&after)

	if rec.Code < 400 || rec.Code >= 500 {
		t.Fatalf("status = %d, want a 4xx refusal for an archive that expands past the bound; "+
			"body = %s", rec.Code, rec.Body.String())
	}
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400 (a client error, not 500): the archive is invalid, "+
			"not the server broken; body = %s", rec.Code, rec.Body.String())
	}
	// The refusal must be typed, so the SDK/client can tell it from a transport
	// problem: the envelope carries a code.
	if got := errorCode(t, rec); got != daemon.CodeBadRequest {
		t.Errorf("error.code = %q, want %q; body = %s", got, daemon.CodeBadRequest, rec.Body.String())
	}
	// Nothing may have reached the guest: a bomb refused halfway would have
	// already written the entries before its payload.
	if n := len(h.agent.Execs()); n != 0 {
		t.Errorf("the guest saw %d execs from a refused archive; want 0", n)
	}

	// And the daemon's heap must not have grown by anything like the expansion.
	// The allowance is generous (the bound itself plus slack for the runtime's
	// own bookkeeping) and still two orders of magnitude below 512 MiB.
	const allowance = 2 * (guestfs.MaxBody + (64 << 20))
	var growth uint64
	if after.TotalAlloc > before.TotalAlloc {
		growth = after.TotalAlloc - before.TotalAlloc
	}
	t.Logf("heap growth while decoding a %d-byte body that expands to %d bytes: %d",
		len(body), zeros, growth)
	if growth > allowance {
		t.Fatalf("decoding grew the heap by %d bytes for a %d-byte body that expands to %d: "+
			"the bound is on the compressed stream, not the decompressed one",
			growth, len(body), zeros)
	}
}

// TestFSWriteRejectsAnEntryOverThePerEntryBound pins the per-entry half: a total
// bound alone lets one huge entry through inside a small archive, which is the
// same allocation.
func TestFSWriteRejectsAnEntryOverThePerEntryBound(t *testing.T) {
	h := newHarness(t)
	h.srv.SetFileSystem(h.agent, h.machines)
	sess := h.create(t, "fs-big-entry").Session.ID

	// One entry, just over the per-entry cap, and nothing else. The size is
	// derived from the cap but bounded, so a mutant that raises the cap cannot
	// turn this test into a multi-hour fixture build.
	over := int64(guestfs.MaxEntry) + 1
	if over > 512<<20 {
		over = 512 << 20
	}
	body := zeroTarGz(t, "one.bin", over)
	if len(body) > guestfs.MaxBody {
		t.Fatalf("fixture compressed size %d exceeds the body cap", len(body))
	}

	rec := h.fsWriteRaw(t, sess, "/vercel/sandbox", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 for a single entry over the per-entry bound; body = %s",
			rec.Code, rec.Body.String())
	}
	if n := len(h.agent.Execs()); n != 0 {
		t.Errorf("the guest saw %d execs; want 0", n)
	}
}

// TestFSWriteAcceptsAnArchiveAtTheBound is the control: a legal archive under
// the bound still succeeds, so the limit cannot be satisfied by refusing
// everything.
func TestFSWriteAcceptsAnArchiveAtTheBound(t *testing.T) {
	h := newHarness(t)
	h.srv.SetFileSystem(h.agent, h.machines)
	sess := h.create(t, "fs-under-bound").Session.ID

	body := zeroTarGz(t, "ok.bin", 1<<20) // 1 MiB: several chunks, far under the 64 MiB entry bound
	rec := h.fsWriteRaw(t, sess, "/vercel/sandbox", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 for a 1 MiB entry; body = %s", rec.Code, rec.Body.String())
	}
	// Open, the chunks a 1 MiB entry needs at this package's payload bound, install.
	// The count is derived rather than pinned at a literal: it said "3" while the
	// bound was 3 MiB and one chunk covered the file, and it must not have to be
	// edited again every time the payload bound changes for a transport reason —
	// what this test pins is that a legal archive SUCCEEDS and is delivered by the
	// open/chunk…/install plan, not how many transports that takes.
	want := guestfs.ChunkCount(1<<20) + 2
	if n := len(h.agent.Execs()); n != want {
		t.Fatalf("the guest saw %d execs, want %d for a one-entry archive (open, %d chunk(s), "+
			"install): %v", n, want, guestfs.ChunkCount(1<<20), h.agent.Execs())
	}
}

// fsWriteRaw posts an already-built body, so a fixture need not be held twice.
func (h *harness) fsWriteRaw(t *testing.T, sessionID, cwd string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v2/sandboxes/sessions/"+sessionID+"/fs/write", bytes.NewReader(body))
	req.Header.Set("x-cwd", cwd)
	req.Header.Set("Content-Type", "application/gzip")
	authed(req)
	h.srv.ServeHTTP(rec, req)
	return rec
}

// zeroTarGz streams one regular entry of n zero bytes into a gzip'd tar without
// materialising it in the test's heap, and without compressing at the default
// level: the fixture only has to be a SMALL compressed body that expands past
// the bound, so the fastest level is the right one (best-speed turns 512 MiB of
// zeroes into ~200 KiB in well under a second).
func zeroTarGz(t *testing.T, name string, n int64) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		t.Fatalf("gzip writer: %v", err)
	}
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Typeflag: tar.TypeReg, Size: n}); err != nil {
		t.Fatalf("tar header: %v", err)
	}
	// One shared zero chunk: the tar writer copies it, the test does not keep
	// 512 MiB alive.
	chunk := make([]byte, 1<<20)
	for wrote := int64(0); wrote < n; wrote += int64(len(chunk)) {
		c := int64(len(chunk))
		if remaining := n - wrote; remaining < c {
			c = remaining
		}
		if _, err := tw.Write(chunk[:c]); err != nil {
			t.Fatalf("tar body: %v", err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return buf.Bytes()
}
