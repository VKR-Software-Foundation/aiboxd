package tests

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"

	"aiboxd/internal/domain/guestfs"
	"archive/tar"
	"bytes"
	"net/http"
	"testing"
)

// A 64 MiB entry CANNOT be delivered in one ttrpc message: the payload rides in
// one ExecProcessRequest argv, and ttrpc refuses any message over 4 MiB
// (channel.v2.10 channel.go:33), while base64 costs 4/3. So the write is
// CHUNKED: one first exec that creates the parents and truncates a staging file
// under /tmp, one exec per chunk that appends a decoded chunk to it, and one
// final exec that chmods and renames it onto the target.
//
// THE HONESTY THIS BUYS BACK: the route uniformly accepts an entry up to
// guestfs.MaxEntry (64 MiB) instead of refusing anything over the ~96 KiB a single
// exec's ONE argv element can carry (MAX_ARG_STRLEN — see guestfs.PayloadMax) —
// which is the regression the delivery fix introduced.
//
// THE SAFETY IT MUST NOT LOSE: nothing is ever written at the TARGET until the
// final rename. An interruption after any chunk leaves a partial file at the
// staging path and NOTHING at the target.
//
// The plan-level arithmetic (guestfs.MaxEntry vs guestfs.PayloadMax, the argv
// budget, the staging path) is pinned in internal/domain/guestfs/tests. What stays here
// is what only a real route can prove: that the HTTP handler DELIVERS an entry at
// the admitted maximum, refuses one byte over it before touching the guest, and
// never leaves a partial file at the target.

// TestFsWriteAcceptsAnEntryExactlyAtTheAdmittedMaximum is the size-honesty test
// the delivery regression broke: a file of guestfs.MaxEntry bytes — the largest
// the decompression bounds admit — must be DELIVERED, not refused just because
// it needs more than one exec.
//
// A chunking path that refuses anything over one payload passes every
// single-chunk test and fails here. So does one that advertises guestfs.MaxEntry
// but only delivers guestfs.PayloadMax bytes: the tree is compared byte for byte.
func TestFsWriteAcceptsAnEntryExactlyAtTheAdmittedMaximum(t *testing.T) {
	h := newHarness(t)
	guest := newContainerGuest()
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-max-entry").Session.ID

	content := bytes.Repeat([]byte{0xa5}, guestfs.MaxEntry)
	const guestPath = "/vercel/sandbox/max.bin"

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "max.bin", typ: tar.TypeReg, mode: 0o644, data: content},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d for an entry of exactly guestfs.MaxEntry (%d) bytes, want 200: the "+
			"route admits it at decompression and must also deliver it; body = %s",
			rec.Code, guestfs.MaxEntry, rec.Body.String())
	}
	got, ok := guest.tree[guestPath]
	if !ok {
		t.Fatalf("nothing landed at %s; the guest tree holds %v", guestPath, guest.files())
	}
	if len(got) != guestfs.MaxEntry {
		t.Fatalf("delivered %d bytes, want %d: the chunked write lost or duplicated a chunk",
			len(got), guestfs.MaxEntry)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("the delivered bytes differ from the archive's content")
	}
	// More than one exec had to happen, or the size above the payload bound was
	// not delivered by chunking at all.
	if len(guest.calls) < 3 {
		t.Fatalf("the guest saw %d commands for a %d-byte entry at a %d-byte payload bound; want "+
			"at least 3 (open, at least one chunk, install)", len(guest.calls), guestfs.MaxEntry, guestfs.PayloadMax)
	}
}

// TestFsWriteRefusesAnEntryOneByteOverTheAdmittedMaximum is the other half: one
// byte OVER guestfs.MaxEntry is a typed 400 and never a 500, and the guest sees
// nothing at all — not even the staging exec.
func TestFsWriteRefusesAnEntryOneByteOverTheAdmittedMaximum(t *testing.T) {
	h := newHarness(t)
	guest := newContainerGuest()
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-over-max-entry").Session.ID

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "toobig.bin", typ: tar.TypeReg, mode: 0o644,
			data: bytes.Repeat([]byte{'z'}, guestfs.MaxEntry+1)},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d for an entry of guestfs.MaxEntry+1 bytes, want a typed 400 (never a "+
			"500); body = %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != httpx.CodeBadRequest {
		t.Errorf("error.code = %q, want %q", code, httpx.CodeBadRequest)
	}
	if len(guest.calls) != 0 {
		t.Fatalf("the guest saw %d commands for a refused archive; want 0: %v", len(guest.calls), guest.calls)
	}
}

// TestFsWriteChunkedBinaryRoundTripsAcrossAChunkBoundary pins that chunking is a
// BYTE EXACT splice, not a per-chunk encode-and-concatenate that assumes
// alignment.
//
// The fixture spans a chunk boundary with a binary run that is neither
// base64-aligned nor text: 0x00, 0xff, a quote, a backslash, a newline and a
// NUL. A path that base64-encodes each chunk independently and decodes them
// concatenated, or that trims a trailing partial quantum, corrupts it.
func TestFsWriteChunkedBinaryRoundTripsAcrossAChunkBoundary(t *testing.T) {
	h := newHarness(t)
	guest := newContainerGuest()
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-chunk-binary").Session.ID

	// Just past one payload bound, so the second chunk starts mid-way through
	// the fixture and is small.
	size := guestfs.PayloadMax + 4099
	content := make([]byte, size)
	for i := range content {
		content[i] = byte(i % 251)
	}
	copy(content, []byte{0x00, 0xff, 0xfe, '\'', '\\', '\n', 0x00})
	copy(content[guestfs.PayloadMax-3:], []byte{0x00, 0xff, ';', '$', '\'', 0x00})

	const guestPath = "/vercel/sandbox/cross.bin"
	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "cross.bin", typ: tar.TypeReg, mode: 0o644, data: content},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d for a %d-byte entry at a %d-byte chunk bound, want 200; body = %s",
			rec.Code, size, guestfs.PayloadMax, rec.Body.String())
	}
	got, ok := guest.tree[guestPath]
	if !ok {
		t.Fatalf("nothing landed at %s; the guest tree holds %v", guestPath, guest.files())
	}
	if !bytes.Equal(got, content) {
		if len(got) != len(content) {
			t.Fatalf("delivered %d bytes, want %d", len(got), len(content))
		}
		for i := range content {
			if got[i] != content[i] {
				t.Fatalf("the delivered bytes diverge at offset %d: got %#x, want %#x", i, got[i], content[i])
			}
		}
	}
}

// TestFsWriteInterruptionNeverLeavesAPartialFileAtTheTarget is the safety claim
// chunking makes, asserted rather than assumed.
//
// A chunked delivery is only acceptable if the TARGET is still installed by one
// atomic rename: an interruption mid-file may leave a staging file under /tmp,
// and the caller learns about it from a 409, but the target path must never
// hold a short file that a later fs/read would return as if it were complete.
//
// The guest is told to fail the SECOND chunk exec — after the first chunk's
// bytes are already staged — and the assertion is that the target is absent.
func TestFsWriteInterruptionNeverLeavesAPartialFileAtTheTarget(t *testing.T) {
	h := newHarness(t)
	guest := newContainerGuest()
	// The first exec opens the staging file, the second stages the first chunk.
	// Failing the third means a chunk already landed at the staging path.
	guest.failExecNumber(3, "sh: write error: No space left on device")
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-interrupted").Session.ID

	const guestPath = "/vercel/sandbox/partial.bin"
	content := bytes.Repeat([]byte{0x5a}, 2*guestfs.PayloadMax+17)
	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "partial.bin", typ: tar.TypeReg, mode: 0o644, data: content},
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d for a delivery the guest refused mid-file, want 409; body = %s",
			rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != httpx.CodeGuestCommandFailed {
		t.Errorf("error.code = %q, want %q", code, httpx.CodeGuestCommandFailed)
	}
	if guest.chunksStaged() == 0 {
		t.Fatal("no chunk was staged before the failure, so this test did not exercise an " +
			"interruption AFTER bytes were written")
	}
	if _, ok := guest.tree[guestPath]; ok {
		t.Fatalf("%s exists after an interrupted chunked write; a partial file landed at the "+
			"target, which is exactly what the single trailing rename exists to prevent", guestPath)
	}
}

// TestFsWriteStagingIsRemovedOnFailure keeps a refused archive from leaking a
// staging file in a container whose /tmp the caller cannot see.
func TestFsWriteStagingIsRemovedOnFailure(t *testing.T) {
	h := newHarness(t)
	guest := newContainerGuest()
	guest.failExecNumber(3, "sh: write error: No space left on device")
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-cleanup").Session.ID

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "big.bin", typ: tar.TypeReg, mode: 0o644,
			data: bytes.Repeat([]byte{0x5a}, 2*guestfs.PayloadMax+17)},
	})
	if rec.Code == http.StatusOK {
		t.Fatalf("status = 200 for a delivery the guest refused mid-file; body = %s", rec.Body.String())
	}
	if staged := guest.chunksStaged(); staged == 0 {
		t.Fatal("no chunk was staged, so nothing about cleanup was exercised")
	}
	if held := guest.stagedFiles(); len(held) != 0 {
		t.Fatalf("staging files survived a refused write: %v", held)
	}
}
