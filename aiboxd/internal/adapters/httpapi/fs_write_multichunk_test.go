package httpapi

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"aiboxd/internal/ports"
)

// TestFsWriteMultiChunkAppendsInOrderAtTheNewBound exercises the chunked delivery
// at the SMALLER bound: the fake guest must receive N appends, in order, whose
// total is the file, and a binary payload spanning a chunk boundary must
// round-trip byte for byte.
//
// The previous bound made one chunk of a 300 KiB file; the corrected bound makes
// three, so this test also pins that the SPLICE is still byte-exact when chunks
// are small enough that base64 quanta no longer align with anything.
func TestFsWriteMultiChunkAppendsInOrderAtTheNewBound(t *testing.T) {
	h := newHarness(t)
	guest := newContainerGuest()
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-multichunk").Session.ID

	// Three chunks plus a tail, so the last append is a partial chunk.
	size := 3*fsWritePayloadMax + 4099
	content := make([]byte, size)
	for i := range content {
		content[i] = byte(i % 251)
	}
	// Non-text bytes exactly astride the first chunk boundary.
	copy(content[fsWritePayloadMax-3:], []byte{0x00, 0xff, 0xfe})

	const guestPath = "/vercel/sandbox/multi.bin"
	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "multi.bin", typ: tar.TypeReg, mode: 0o644, data: content},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d for a %d-byte entry at a %d-byte chunk bound, want 200; body = %s",
			rec.Code, size, fsWritePayloadMax, rec.Body.String())
	}

	wantChunks := fsWriteChunkCount(size)
	if got := guest.chunksStaged(); got != wantChunks {
		t.Fatalf("the guest staged %d chunks, want %d (ceil(%d/%d))",
			got, wantChunks, size, fsWritePayloadMax)
	}
	// The appends must all target the same staging file, in order, and the total
	// must be the file: a chunk written to a second staging path, or a chunk
	// duplicated/skipped, breaks both. appends also records the open and the
	// install as "", so those are filtered out.
	if got := guest.chunksStaged(); got != wantChunks {
		t.Fatalf("%d chunk appends recorded, want %d", got, wantChunks)
	}
	first := ""
	for i, tmp := range guest.appends {
		if tmp == "" {
			continue
		}
		if first == "" {
			first = tmp
		}
		if tmp != first {
			t.Fatalf("append %d targeted %q, not the first staging path %q: chunks were split "+
				"across files", i, tmp, first)
		}
	}
	got, ok := guest.tree[guestPath]
	if !ok {
		t.Fatalf("nothing landed at %s; the guest tree holds %v", guestPath, guest.files())
	}
	if len(got) != size {
		t.Fatalf("delivered %d bytes, want %d", len(got), size)
	}
	if !bytes.Equal(got, content) {
		for i := range content {
			if got[i] != content[i] {
				t.Fatalf("delivered bytes diverge at offset %d: got %#x, want %#x", i, got[i], content[i])
			}
		}
	}
}

// TestFsWriteAYearOfChunksStaysBounded is the 64 MiB command-list test.
//
// fsWriteMaxEntry stays 64 MiB, and the corrected per-chunk bound makes that
// ~683 execs instead of ~21. That is the accepted cost of a route that works, and
// this pins the arithmetic so it cannot silently become 6830: a chunk count that
// is off by a factor of ten is a tenfold increase in guest round trips for every
// large write.
//
// It asserts FINITE and CORRECT — the plan builds, every exec after the open and
// before the install is an append, and the total covered is the entry — without
// adding a memory path: the content is materialised once, exactly as the
// decompression bounds already allow, and the commands hold base64 ENCODINGS of
// slices of it rather than fresh copies of anything new.
func TestFsWriteAYearOfChunksStaysBounded(t *testing.T) {
	content := bytes.Repeat([]byte{0x5a}, fsWriteMaxEntry)
	cmds, staging, err := fileWriteCommands(ports.GuestFile{
		Path:    "/vercel/sandbox/huge.bin",
		Mode:    0o644,
		Content: content,
	})
	if err != nil {
		t.Fatalf("fileWriteCommands at fsWriteMaxEntry: %v", err)
	}

	wantChunks := (fsWriteMaxEntry + fsWritePayloadMax - 1) / fsWritePayloadMax
	if got := len(cmds); got != wantChunks+2 {
		t.Fatalf("the plan for a %d-byte entry is %d execs, want %d chunks + open + install = %d",
			fsWriteMaxEntry, got, wantChunks, wantChunks+2)
	}
	if wantChunks < 500 {
		t.Fatalf("a %d-byte entry needs only %d chunks at fsWritePayloadMax = %d: the bound is "+
			"still sized by something other than MAX_ARG_STRLEN",
			fsWriteMaxEntry, wantChunks, fsWritePayloadMax)
	}
	if !strings.HasPrefix(staging, fsWriteTmp+"/") {
		t.Fatalf("staging path %q is not in %q", staging, fsWriteTmp)
	}

	// Every chunk must decode, and the decoded lengths must sum to the content,
	// so no chunk is lost, duplicated or truncated.
	var total int
	for i, cmd := range cmds[1 : len(cmds)-1] {
		script := cmd.Args[1]
		const start, pipe = "printf %s ", " | base64 -d >> "
		if len(script) < len(start)+len(pipe) || script[:len(start)] != start {
			t.Fatalf("exec %d is not an append: %.60q", i+1, script)
		}
		word, rest, ok := cutSingleQuoted(script[len(start):])
		if !ok || len(rest) < len(pipe) || rest[:len(pipe)] != pipe {
			t.Fatalf("exec %d does not end in %q: %.60q", i+1, pipe, script)
		}
		decoded, err := base64.StdEncoding.DecodeString(word)
		if err != nil {
			t.Fatalf("exec %d carries invalid base64: %v", i+1, err)
		}
		if len(decoded) > fsWritePayloadMax {
			t.Fatalf("exec %d decodes to %d bytes, over fsWritePayloadMax = %d",
				i+1, len(decoded), fsWritePayloadMax)
		}
		total += len(decoded)
	}
	if total != fsWriteMaxEntry {
		t.Fatalf("the chunks decode to %d bytes total, want %d", total, fsWriteMaxEntry)
	}
}
