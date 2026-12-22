package tests

import (
	"aiboxd/internal/adapters/inbound/daemon/httpx"

	"archive/tar"
	"net/http"
	"testing"
)

// TestFsWriteDirectoryOnlyArchiveCreatesAndChmodsTheDirectory pins that an
// explicit tar directory entry is DELIVERED, not silently dropped: the route
// answers 200 only after creating the directory and applying its mode, and a
// directory-only archive no longer returns 200 while creating nothing.
func TestFsWriteDirectoryOnlyArchiveCreatesAndChmodsTheDirectory(t *testing.T) {
	h := newHarness(t)
	guest := newContainerGuest()
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-dir-only").Session.ID

	const dir = "/vercel/sandbox/empty/nested"
	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "empty/nested", typ: tar.TypeDir, mode: 0o750},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("fs/write of a directory-only archive: status = %d, want 200; body = %s",
			rec.Code, rec.Body.String())
	}
	if !guest.dirs[dir] {
		t.Fatalf("%s was not created by a directory-only archive; guest dirs = %v", dir, guest.dirs)
	}
	if got := guest.dirModes[dir]; got != "0750" {
		t.Fatalf("directory %s mode = %q, want %q: the entry's chmod was not delivered",
			dir, got, "0750")
	}
	if len(guest.calls) != 1 {
		t.Fatalf("guest saw %d commands for one directory entry, want 1 (mkdir+chmod): %v",
			len(guest.calls), guest.calls)
	}
	if held := guest.stagedFiles(); len(held) != 0 {
		t.Fatalf("a directory entry left staging files behind: %v", held)
	}
}

// TestFsWriteDirectoryRefusalIsA409WithoutCleanupExec pins the error path for a
// directory entry: a guest refusal maps to the same 409 guest_command_failed as
// a file, and because a directory has no staging file (tmp == "") no `rm -f --`
// cleanup exec is attempted.
func TestFsWriteDirectoryRefusalIsA409WithoutCleanupExec(t *testing.T) {
	h := newHarness(t)
	guest := newContainerGuest()
	guest.failEveryExec("mkdir: cannot create directory: Read-only file system")
	h.srv.SetFileSystem(guest, h.machines)
	sess := h.create(t, "fs-write-dir-refused").Session.ID

	rec := h.fsWrite(t, sess, "/vercel/sandbox", []tarEntry{
		{name: "ro", typ: tar.TypeDir, mode: 0o755},
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d for a refused directory entry, want 409; body = %s",
			rec.Code, rec.Body.String())
	}
	if code := errorCode(t, rec); code != httpx.CodeGuestCommandFailed {
		t.Errorf("error.code = %q, want %q", code, httpx.CodeGuestCommandFailed)
	}
	if len(guest.calls) != 1 {
		t.Fatalf("guest saw %d commands for a refused directory entry, want 1 (no rm cleanup "+
			"for the empty staging path): %v", len(guest.calls), guest.calls)
	}
}
