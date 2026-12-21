package tests

import (
	"aiboxd/internal/domain/guestfs"
	"bytes"
	"path"
	"strings"
	"testing"
)

// TestFsWriteStagingPathIsUniquePerCall pins that two FileWriteCommands calls
// for the same target do not share a staging file.
//
// A staging path derived only from the entry path collides when two writes of
// the same target run concurrently: one call's `: >` truncates the other's
// staging file and their chunks interleave, so the rename installs a mix. Each
// call must still use ONE fixed-length staging path for all of its own chunks.
func TestFsWriteStagingPathIsUniquePerCall(t *testing.T) {
	f := guestfs.GuestFile{
		Path:    "/vercel/sandbox/same.bin",
		Mode:    0o644,
		Content: bytes.Repeat([]byte{0x41}, guestfs.PayloadMax+1),
	}
	cmds1, staging1, err := guestfs.FileWriteCommands(f)
	if err != nil {
		t.Fatalf("first FileWriteCommands: %v", err)
	}
	cmds2, staging2, err := guestfs.FileWriteCommands(f)
	if err != nil {
		t.Fatalf("second FileWriteCommands: %v", err)
	}
	if staging1 == staging2 {
		t.Fatalf("two FileWriteCommands calls for the same path share staging path %q; "+
			"concurrent writes would interleave their chunks", staging1)
	}
	if len(staging1) != 83 || len(staging2) != 83 {
		t.Errorf("staging path lengths = %d and %d, want the fixed 83-byte form so "+
			"PayloadMax's worst-case quoting bound still holds", len(staging1), len(staging2))
	}
	for label, tc := range map[string]struct {
		cmds    []guestfs.Command
		staging string
	}{
		"first":  {cmds1, staging1},
		"second": {cmds2, staging2},
	} {
		if dir := path.Dir(tc.staging); dir != guestfs.TmpDir {
			t.Errorf("%s staging path %q is in %q, want %q", label, tc.staging, dir, guestfs.TmpDir)
		}
		if len(tc.staging) >= 4096 {
			t.Errorf("%s staging path is %d bytes, over PATH_MAX", label, len(tc.staging))
		}
		for i, cmd := range tc.cmds {
			joined := strings.Join(cmd.Args, " ")
			if !strings.Contains(joined, tc.staging) {
				t.Errorf("%s call exec %d does not address its own staging path %q: %s",
					label, i, tc.staging, joined)
			}
		}
	}
}
