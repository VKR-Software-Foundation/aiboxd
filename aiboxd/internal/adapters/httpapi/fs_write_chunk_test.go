package httpapi

import (
	"archive/tar"
	"bytes"
	"net/http"
	"os"
	"path"
	"strings"
	"testing"

	"aiboxd/internal/ports"
)

// A 64 MiB entry CANNOT be delivered in one ttrpc message: the payload rides in
// one ExecProcessRequest argv, and ttrpc refuses any message over 4 MiB
// (channel.v2.10 channel.go:33), while base64 costs 4/3. So the write is
// CHUNKED: one first exec that creates the parents and truncates a staging file
// under /tmp, one exec per chunk that appends a decoded chunk to it, and one
// final exec that chmods and renames it onto the target.
//
// THE HONESTY THIS BUYS BACK: the route uniformly accepts an entry up to
// fsWriteMaxEntry (64 MiB) instead of refusing anything over the ~96 KiB a single
// exec's ONE argv element can carry (MAX_ARG_STRLEN — see fsWritePayloadMax in
// handlers_fs.go) — which is the regression the delivery fix introduced.
//
// THE SAFETY IT MUST NOT LOSE: nothing is ever written at the TARGET until the
// final rename. An interruption after any chunk leaves a partial file at the
// staging path and NOTHING at the target.

// TestFsWritePayloadChunksCoverOneEntry is the RELATIONSHIP PIN.
//
// Two constants decide what this route accepts, and they contradicted each
// other once already: fsWriteMaxEntry (the per-allocation / decompression bound,
// 64 MiB) and fsWritePayloadMax (what one argv element can carry, ~96 KiB,
// bounded by MAX_ARG_STRLEN rather than by the 4 MiB ttrpc frame).
// They cannot be equal — the transport does not move 64 MiB — so the contract
// is that the second DIVIDES the first, and that the chunk count is what bridges
// them:
//
//	chunks = ceil(fsWriteMaxEntry / fsWritePayloadMax)
//
// A future edit that lowers fsWriteMaxEntry below one payload (its chunking path
// becomes dead code), or shifts either constant so the chunk count no longer
// covers or no longer minimally covers the entry bound, reddens THIS test.
//
// One edit is caught elsewhere, on purpose: raising fsWriteMaxEntry alone is
// still arithmetically consistent here, but it also raises the decompression
// bound, which the 256 MiB total and the bomb test refuse —
// TestFsWriteAcceptsAnEntryExactlyAtTheAdmittedMaximum tries to deliver an entry
// of exactly fsWriteMaxEntry bytes and gets the typed 400 from the total bound.
// The two tests together are the pin; neither alone is.
func TestFsWritePayloadChunksCoverOneEntry(t *testing.T) {
	if fsWritePayloadMax <= 0 {
		t.Fatalf("fsWritePayloadMax = %d, want a positive per-message payload bound", fsWritePayloadMax)
	}
	if fsWriteMaxEntry <= fsWritePayloadMax {
		t.Fatalf("fsWriteMaxEntry = %d and fsWritePayloadMax = %d: the entry bound must cover a "+
			"multi-chunk file, otherwise the chunked path above one payload is dead code and the "+
			"route silently accepts less than it claims", fsWriteMaxEntry, fsWritePayloadMax)
	}

	chunks := fsWriteChunkCount(fsWriteMaxEntry)
	if got, want := chunks*fsWritePayloadMax, fsWriteMaxEntry; got < want {
		t.Fatalf("fsWriteChunkCount(fsWriteMaxEntry) = %d chunks of %d bytes = %d bytes total, which "+
			"does not COVER fsWriteMaxEntry = %d: an entry of exactly the admitted maximum would be "+
			"refused by the delivery bound", chunks, fsWritePayloadMax, got, want)
	}
	// One chunk fewer must NOT cover it, or the count is not the minimum and the
	// relationship is merely "bigger than needed" rather than pinned.
	if got := (chunks - 1) * fsWritePayloadMax; got >= fsWriteMaxEntry {
		t.Fatalf("%d chunks of %d bytes = %d already covers fsWriteMaxEntry = %d, so "+
			"fsWriteChunkCount returned more chunks than the entry needs",
			chunks-1, fsWritePayloadMax, got, fsWriteMaxEntry)
	}
}

// TestFsWriteAcceptsAnEntryExactlyAtTheAdmittedMaximum is the size-honesty test
// the delivery regression broke: a file of fsWriteMaxEntry bytes — the largest
// the decompression bounds admit — must be DELIVERED, not refused just because
// it needs more than one exec.
//
// A chunking path that refuses anything over one payload passes every
// single-chunk test and fails here. So does one that advertises fsWriteMaxEntry
// but only delivers fsWritePayloadMax bytes: the tree is compared byte for byte.
func TestFsWriteAcceptsAnEntryExactlyAtTheAdmittedMaximum(t *testing.T) {
	h := newHarness(t)
	guest := newContainerGuest()
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-max-entry").Session.ID

	content := bytes.Repeat([]byte{0xa5}, fsWriteMaxEntry)
	const guestPath = "/vercel/sandbox/max.bin"

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "max.bin", typ: tar.TypeReg, mode: 0o644, data: content},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d for an entry of exactly fsWriteMaxEntry (%d) bytes, want 200: the "+
			"route admits it at decompression and must also deliver it; body = %s",
			rec.Code, fsWriteMaxEntry, rec.Body.String())
	}
	got, ok := guest.tree[guestPath]
	if !ok {
		t.Fatalf("nothing landed at %s; the guest tree holds %v", guestPath, guest.files())
	}
	if len(got) != fsWriteMaxEntry {
		t.Fatalf("delivered %d bytes, want %d: the chunked write lost or duplicated a chunk",
			len(got), fsWriteMaxEntry)
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("the delivered bytes differ from the archive's content")
	}
	// More than one exec had to happen, or the size above the payload bound was
	// not delivered by chunking at all.
	if len(guest.calls) < 3 {
		t.Fatalf("the guest saw %d commands for a %d-byte entry at a %d-byte payload bound; want "+
			"at least 3 (open, at least one chunk, install)", len(guest.calls), fsWriteMaxEntry, fsWritePayloadMax)
	}
}

// TestFsWriteRefusesAnEntryOneByteOverTheAdmittedMaximum is the other half: one
// byte OVER fsWriteMaxEntry is a typed 400 and never a 500, and the guest sees
// nothing at all — not even the staging exec.
func TestFsWriteRefusesAnEntryOneByteOverTheAdmittedMaximum(t *testing.T) {
	h := newHarness(t)
	guest := newContainerGuest()
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-over-max-entry").Session.ID

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "toobig.bin", typ: tar.TypeReg, mode: 0o644,
			data: bytes.Repeat([]byte{'z'}, fsWriteMaxEntry+1)},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d for an entry of fsWriteMaxEntry+1 bytes, want a typed 400 (never a "+
			"500); body = %s", rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != CodeBadRequest {
		t.Errorf("error.code = %q, want %q", code, CodeBadRequest)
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
	size := fsWritePayloadMax + 4099
	content := make([]byte, size)
	for i := range content {
		content[i] = byte(i % 251)
	}
	copy(content, []byte{0x00, 0xff, 0xfe, '\'', '\\', '\n', 0x00})
	copy(content[fsWritePayloadMax-3:], []byte{0x00, 0xff, ';', '$', '\'', 0x00})

	const guestPath = "/vercel/sandbox/cross.bin"
	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "cross.bin", typ: tar.TypeReg, mode: 0o644, data: content},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d for a %d-byte entry at a %d-byte chunk bound, want 200; body = %s",
			rec.Code, size, fsWritePayloadMax, rec.Body.String())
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

// TestFsWriteOnlyTheLastExecCanCreateTheTarget is the structural half of the
// safety claim above: it needs no fault injection, so it cannot be satisfied by
// a test that merely fails at the wrong moment.
//
// In the plan for a multi-chunk file, the target path may appear ONLY in the
// final exec. A chunk that names the target (appending partial bytes to it), or
// an install placed before the last chunk (renaming a short file onto it),
// reddens this immediately — and both are exactly the ways a chunked write can
// put a partial file where the caller will read it.
func TestFsWriteOnlyTheLastExecCanCreateTheTarget(t *testing.T) {
	const target = "/vercel/sandbox/multi.bin"
	cmds, staging, err := fileWriteCommands(ports.GuestFile{
		Path:    target,
		Mode:    0o644,
		Content: bytes.Repeat([]byte{0x42}, 3*fsWritePayloadMax+5),
	})
	if err != nil {
		t.Fatalf("fileWriteCommands: %v", err)
	}
	if len(cmds) < 4 {
		t.Fatalf("a %d-byte file produced %d execs; want an open, several chunks and an install",
			3*fsWritePayloadMax+5, len(cmds))
	}
	for i, cmd := range cmds {
		last := i == len(cmds)-1
		for _, arg := range cmd.Args {
			// The staging path is hex-encoded, so the plain target path can only
			// appear where a command addresses the target itself.
			if strings.Contains(arg, target) && !last {
				// The arg may be a multi-megabyte payload; quote only enough to
				// see where the target appeared.
				t.Fatalf("exec %d of %d names the target %q before the final rename: %.120q",
					i, len(cmds), target, arg)
			}
		}
	}
	if !strings.Contains(strings.Join(cmds[len(cmds)-1].Args, " "), "mv -f -- ") {
		t.Fatalf("the last exec is not the rename that installs the file: %v", cmds[len(cmds)-1].Args)
	}
	if dir := path.Dir(staging); dir != fsWriteTmp {
		t.Fatalf("staging path %q is not in %q", staging, fsWriteTmp)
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
	content := bytes.Repeat([]byte{0x5a}, 2*fsWritePayloadMax+17)
	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "partial.bin", typ: tar.TypeReg, mode: 0o644, data: content},
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d for a delivery the guest refused mid-file, want 409; body = %s",
			rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != CodeGuestCommandFailed {
		t.Errorf("error.code = %q, want %q", code, CodeGuestCommandFailed)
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

// TestFsWriteChunkURLIsCollisionFree pins the staging path.
//
// The staging name is derived from the ENTRY, not from /tmp/<base> alone: two
// archives writing the same basename concurrently would otherwise interleave
// their chunks into one staging file, and the rename would install the mix.
func TestFsWriteChunkURLIsCollisionFree(t *testing.T) {
	entry := "/tmp"
	other := "/other/tmp"
	if fsWriteChunkTmp(entry) == fsWriteChunkTmp(other) {
		t.Fatalf("staging path for %q and %q is the same (%q): two concurrent writes of the same "+
			"basename would interleave their chunks", entry, other, fsWriteChunkTmp(entry))
	}
	if dir := path.Dir(fsWriteChunkTmp(entry)); dir != "/tmp" {
		t.Fatalf("the staging file lives in %q, want /tmp: it must be on the container's own "+
			"filesystem so the final rename is not an EXDEV", dir)
	}
	// The staging name must not be the entry's own path: that would install
	// chunks straight onto the target.
	if fsWriteChunkTmp(entry) == entry {
		t.Fatalf("staging path %q IS the entry path: chunks would land at the target", entry)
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
			data: bytes.Repeat([]byte{0x5a}, 2*fsWritePayloadMax+17)},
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

// TestFsWriteHostTmpIsNotUsed is a guard on the TEST fixtures, not on the
// handler: the staging path is a GUEST path and nothing in this package may open
// it on the host.
func TestFsWriteHostTmpIsNotUsed(t *testing.T) {
	p := fsWriteChunkTmp("/vercel/sandbox/a.txt")
	if _, err := os.Stat(p); err == nil {
		t.Fatalf("%s exists on the HOST: the staging path is being written locally", p)
	}
	if !strings.HasPrefix(p, fsWriteTmp+"/") {
		t.Fatalf("staging path %q is not under %q", p, fsWriteTmp)
	}
}
