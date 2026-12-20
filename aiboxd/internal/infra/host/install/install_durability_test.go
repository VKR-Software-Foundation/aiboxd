package install

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// errTestInjected is the failure a seam returns to prove the failure path.
var errTestInjected = errors.New("injected failure")

// installOptions returns the options an install uses for a staging DESTDIR,
// pointed at a seeded asset tree. Minimal local copy for this white-box test.
func installOptions(assetsDir, destdir string) *Opts {
	opts := DefaultOpts()
	opts.AssetsDir = assetsDir
	opts.DestDir = destdir
	return opts
}

// This file pins the DURABILITY half of `aiboxd install`: installContent's doc
// says the destination is written, fsync'd and renamed, so a power loss after a
// successful install cannot leave a half-written unit or config behind. The
// assertion is made on the SYSCALLS, through the fsim seam, because a unit test
// cannot lose power: what it can prove is that every byte reached the disk BEFORE
// the rename, and that the rename itself reached the directory's metadata.

// fsyncRecorder is the fsim stand-in: it records the Sync calls and the Close
// that follows them, in order, so the test can read the durability sequence.
type fsyncRecorder struct {
	mu    sync.Mutex
	path  string
	order []string
}

func (r *fsyncRecorder) record(step string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.order = append(r.order, step)
}

func (r *fsyncRecorder) events() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.order...)
}

// installRecorder replaces the production fsim for one test.
func installRecorder(t *testing.T) *fsyncRecorder {
	t.Helper()
	rec := &fsyncRecorder{}
	prev := FS
	FS = FSFuncs{
		CreateTemp: func(dir, pattern string) (*os.File, error) {
			rec.record("create:" + pattern)
			return os.CreateTemp(dir, pattern)
		},
		SyncFile: func(f *os.File) error {
			rec.record("sync-file")
			return f.Sync()
		},
		CloseFile: func(f *os.File) error {
			rec.record("close")
			return f.Close()
		},
		Rename: func(oldpath, newpath string) error {
			rec.record("rename")
			return os.Rename(oldpath, newpath)
		},
		SyncDir: func(path string) error {
			rec.record("sync-dir")
			return syncDirReal(path)
		},
		Symlink: os.Symlink,
		Remove:  os.Remove,
	}
	t.Cleanup(func() { FS = prev })
	return rec
}

// TestInstallContentSyncsBeforeTheRename is the doc's claim, asserted as an
// ORDER: the temp file is fsync'd and closed before the rename, and the
// destination directory is fsync'd after it. A version that writes, chmods,
// closes and renames has none of the first Sync and none of the last, which is
// exactly the defect the doc used to overstate.
//
// MUTATION: drop the file Sync -> red (the sequence has no "sync-file" before
// "rename"). Drop the directory Sync -> red (no "sync-dir" at all). Sync after
// the rename instead of before -> red on the order.
func TestInstallContentSyncsBeforeTheRename(t *testing.T) {
	rec := installRecorder(t)
	dest := t.TempDir()
	opts := installOptions(t.TempDir(), dest)

	var errb bytes.Buffer
	if code := Content(opts, "/etc/aiboxd/config.toml.example", "body\n", 0o644, &errb); code != 0 {
		t.Fatalf("installContent exited %d: %s", code, errb.String())
	}

	got := rec.events()
	want := []string{"create:.aiboxd-install-*", "sync-file", "close", "rename", "sync-dir"}
	if len(got) != len(want) {
		t.Fatalf("durability sequence = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("durability sequence = %v, want %v (step %d)", got, want, i+1)
		}
	}

	full := opts.under("/etc/aiboxd/config.toml.example")
	body, err := os.ReadFile(full)
	if err != nil {
		t.Fatalf("read installed file: %v", err)
	}
	if string(body) != "body\n" {
		t.Errorf("installed body = %q, want %q", body, "body\n")
	}
	if fi, err := os.Stat(full); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("installed mode = %v, %v; want 0644", fi.Mode(), err)
	}
}

// TestInstallSymlinkIsAtomicAcrossReinstall: -f semantics replace the link, and a
// replacement must not go through a window where the path does not exist (an
// unlink followed by a symlink). The seam proves a temp symlink is created and
// renamed over the old one, and that the directory is synced afterwards.
//
// MUTATION: remove-then-symlink -> red, because no symlink or rename is recorded.
func TestInstallSymlinkIsAtomicAcrossReinstall(t *testing.T) {
	rec := installRecorder(t)
	dest := t.TempDir()
	opts := installOptions(t.TempDir(), dest)

	full := opts.under("/usr/local/bin/aiboxd")
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(full, []byte("old\n"), 0o755); err != nil {
		t.Fatalf("seed old file: %v", err)
	}

	if err := Symlink(opts, "/usr/local/bin/aiboxd", "/usr/local/lib/aiboxd/aiboxd"); err != nil {
		t.Fatalf("installSymlink: %v", err)
	}
	target, err := os.Readlink(full)
	if err != nil {
		t.Fatalf("installed path is not a symlink: %v", err)
	}
	if target != "/usr/local/lib/aiboxd/aiboxd" {
		t.Errorf("symlink target = %q", target)
	}
	got := rec.events()
	sawRename, sawDirSync := false, false
	for i, step := range got {
		if step == "rename" {
			sawRename = true
			for _, after := range got[i+1:] {
				if after == "sync-dir" {
					sawDirSync = true
				}
			}
		}
	}
	if !sawRename {
		t.Errorf("installSymlink did not rename a temp link over the old one: %v", got)
	}
	if !sawDirSync {
		t.Errorf("installSymlink did not sync the directory after the rename: %v", got)
	}
}

// TestInstallLeavesNoTempFileOnFailure: a failed write must not leave the temp
// name behind, because the next install would look like it succeeded.
func TestInstallLeavesNoTempFileOnFailure(t *testing.T) {
	prev := FS
	FS = FSFuncs{
		CreateTemp: os.CreateTemp,
		SyncFile: func(f *os.File) error {
			return errTestInjected
		},
		CloseFile: func(f *os.File) error { return f.Close() },
		Rename:    os.Rename,
		SyncDir:   syncDirReal,
		Symlink:   os.Symlink,
		Remove:    os.Remove,
	}
	t.Cleanup(func() { FS = prev })

	dest := t.TempDir()
	opts := installOptions(t.TempDir(), dest)
	var errb bytes.Buffer
	if code := Content(opts, "/etc/aiboxd/config.toml.example", "x\n", 0o644, &errb); code == 0 {
		t.Fatal("installContent succeeded with a failing fsync")
	}
	entries, err := os.ReadDir(filepath.Join(dest, "etc/aiboxd"))
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("a failed install left %d file(s) behind", len(entries))
	}
}
