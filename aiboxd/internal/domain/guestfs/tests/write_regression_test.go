package tests

import (
	"errors"
	"path"
	"strings"
	"testing"

	"aiboxd/internal/domain/guestfs"
)

// TestFsWriteStagingPathFitsPathMax pins that the staging name does not grow
// with the entry path. Hex-encoding the entry path made a legal 4095-byte entry
// produce an 8211-byte staging path, which no guest syscall can address.
func TestFsWriteStagingPathFitsPathMax(t *testing.T) {
	long := fsWorstCasePath()
	if len(long) != 4095 {
		t.Fatalf("fixture path length = %d, want the longest legal path 4095", len(long))
	}
	tmp := guestfs.ChunkTmp(long)
	if len(tmp) >= 4096 {
		t.Fatalf("staging path for a %d-byte entry is %d bytes (%q): over PATH_MAX 4096",
			len(long), len(tmp), tmp)
	}
	if dir := path.Dir(tmp); dir != "/tmp" {
		t.Fatalf("staging path %q is not in /tmp", tmp)
	}
	cmds, staging, err := guestfs.FileWriteCommands(guestfs.GuestFile{
		Path:    long,
		Mode:    0o644,
		Content: []byte("x"),
	})
	if err != nil {
		t.Fatalf("FileWriteCommands on a legal 4095-byte path: %v", err)
	}
	if len(staging) >= 4096 {
		t.Fatalf("returned staging path is %d bytes, over PATH_MAX", len(staging))
	}
	if len(cmds) != 3 {
		t.Fatalf("plan for a small file has %d execs, want open + one append + install", len(cmds))
	}
}

// TestFsWriteRefusesPathAtPathMax pins the other half of the bound: a path of
// PATH_MAX bytes itself (no room for the NUL) is refused with a clear error.
func TestFsWriteRefusesPathAtPathMax(t *testing.T) {
	legal := fsWorstCasePath()
	if _, _, err := guestfs.FileWriteCommands(guestfs.GuestFile{
		Path:    legal,
		Mode:    0o644,
		Content: []byte("x"),
	}); err != nil {
		t.Fatalf("a 4095-byte path was refused: %v", err)
	}

	over := legal + "x"
	if len(over) != 4096 {
		t.Fatalf("fixture over-length path = %d bytes, want 4096", len(over))
	}
	_, _, err := guestfs.FileWriteCommands(guestfs.GuestFile{
		Path:    over,
		Mode:    0o644,
		Content: []byte("x"),
	})
	if err == nil {
		t.Fatal("FileWriteCommands accepted a 4096-byte path, which has no room for PATH_MAX's NUL")
	}
	if !errors.Is(err, guestfs.ErrBadPath) {
		t.Errorf("error = %v, want ErrBadPath", err)
	}
	if !strings.Contains(err.Error(), "PATH_MAX") {
		t.Errorf("error = %q, want it to name PATH_MAX", err)
	}
}

// TestFsWriteDirectoryEmitsMkdirAndChmod pins that a directory entry is not
// silently dropped or installed as a file: it creates the directory and applies
// its mode (and owner when one is named).
func TestFsWriteDirectoryEmitsMkdirAndChmod(t *testing.T) {
	const dir = "/vercel/sandbox/empty/sub"
	cmds, staging, err := guestfs.FileWriteCommands(guestfs.GuestFile{
		Path: dir,
		Mode: 0o750,
		Dir:  true,
	})
	if err != nil {
		t.Fatalf("FileWriteCommands for a directory: %v", err)
	}
	if len(cmds) != 1 {
		t.Fatalf("directory plan has %d execs, want one mkdir+chmod exec", len(cmds))
	}
	if staging != "" {
		t.Errorf("directory plan returned staging path %q, want empty: a directory has no staging file", staging)
	}
	script := cmds[0].Args[1]
	for _, want := range []string{
		"mkdir -p -- " + guestfs.ShellQuote(dir),
		"chmod -- 0750 " + guestfs.ShellQuote(dir),
	} {
		if !strings.Contains(script, want) {
			t.Errorf("directory script = %q, want it to contain %q", script, want)
		}
	}
	for _, bad := range []string{": >", "mv -f --", "base64 -d"} {
		if strings.Contains(script, bad) {
			t.Errorf("directory script = %q must not contain file staging %q", script, bad)
		}
	}
}

// TestFsWriteOwnershipIsApplied pins that a non-root uid/gid is not silently
// dropped: it is applied with chown before the mode (chown can clear mode bits).
func TestFsWriteOwnershipIsApplied(t *testing.T) {
	cmds, _, err := guestfs.FileWriteCommands(guestfs.GuestFile{
		Path:    "/vercel/sandbox/owned.txt",
		Mode:    0o640,
		Uid:     1000,
		Gid:     2000,
		Content: []byte("x"),
	})
	if err != nil {
		t.Fatalf("FileWriteCommands: %v", err)
	}
	install := cmds[len(cmds)-1].Args[1]
	if !strings.Contains(install, "chown -- 1000:2000 ") {
		t.Fatalf("install script = %q, want it to apply chown 1000:2000", install)
	}
	if strings.Index(install, "chown -- 1000:2000 ") > strings.Index(install, "chmod -- 0640 ") {
		t.Errorf("install script = %q: chown must run before chmod so chown cannot clear mode bits", install)
	}
	if !strings.Contains(install, "mv -f -- ") {
		t.Errorf("install script = %q, want the final rename", install)
	}

	dirCmds, _, err := guestfs.FileWriteCommands(guestfs.GuestFile{
		Path: "/vercel/sandbox/owned-dir",
		Mode: 0o700,
		Uid:  123,
		Gid:  456,
		Dir:  true,
	})
	if err != nil {
		t.Fatalf("FileWriteCommands for owned directory: %v", err)
	}
	dirScript := dirCmds[0].Args[1]
	if !strings.Contains(dirScript, "chown -- 123:456 ") {
		t.Errorf("directory script = %q, want chown 123:456", dirScript)
	}
	if strings.Index(dirScript, "chown -- 123:456 ") > strings.Index(dirScript, "chmod -- 0700 ") {
		t.Errorf("directory script = %q: chown must run before chmod", dirScript)
	}
}

// TestFsWriteZeroOwnerDoesNotEmitChown keeps the default 0:0 entry on the
// existing install shape: emitting chown 0:0 would fail for a container whose
// exec user is unprivileged, and would break the daemon's delivery model.
func TestFsWriteZeroOwnerDoesNotEmitChown(t *testing.T) {
	cmds, _, err := guestfs.FileWriteCommands(guestfs.GuestFile{
		Path:    "/vercel/sandbox/plain.txt",
		Mode:    0o644,
		Content: []byte("x"),
	})
	if err != nil {
		t.Fatalf("FileWriteCommands: %v", err)
	}
	for i, cmd := range cmds {
		if strings.Contains(cmd.Args[1], "chown") {
			t.Errorf("exec %d = %q emits chown for a 0:0 entry", i, cmd.Args[1])
		}
	}
}
