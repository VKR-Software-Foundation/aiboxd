package tests

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// This file pins the durability of the assets installer's two commit points: the
// archive rename in ensureArchive, and the member rename in installTmp. Both are
// "write a temp file, fsync it, rename it into place" — the fsync is what makes
// the rename safe across a power loss, and without it the rename can reach the
// disk while the DATA it points at has not.

// assetsFSRecorder is the fsyncRecorder half of this package's tests: it records
// the durability syscalls in order.
type assetsFSRecorder struct {
	order []string
}

func (r *assetsFSRecorder) record(step string) { r.order = append(r.order, step) }

// withAssetsFS builds a per-test Deps whose filesystem hooks record the
// durability calls. Nothing global is replaced, so the test is parallel-safe.
func withAssetsFS(t *testing.T, syncErr error) (fetch.Deps, *assetsFSRecorder) {
	t.Helper()
	rec := &assetsFSRecorder{}
	deps := fetch.Deps{
		Arch: "amd64",
		FS: &fetch.AssetsFSFuncs{
			SyncFile: func(f *os.File) error {
				rec.record("sync-file")
				return syncErr
			},
			SyncDir: func(path string) error {
				rec.record("sync-dir")
				return nil
			},
			Rename: func(oldpath, newpath string) error {
				rec.record("rename")
				return os.Rename(oldpath, newpath)
			},
			Chmod: os.Chmod,
		},
	}
	return deps, rec
}

// TestInstallTmpSyncsThenRenames: the temp member is fsync'd before the rename,
// and the destination directory is fsync'd after it.
//
// MUTATION: drop the file Sync -> red (no "sync-file" before "rename"). Drop the
// directory Sync -> red (no "sync-dir").
func TestInstallTmpSyncsThenRenames(t *testing.T) {
	deps, rec := withAssetsFS(t, nil)
	dir := t.TempDir()
	tmp := filepath.Join(dir, "member.tmp")
	if err := os.WriteFile(tmp, []byte("payload"), 0o600); err != nil {
		t.Fatalf("seed tmp: %v", err)
	}
	dest := filepath.Join(dir, "member")
	if err := deps.InstallTmp(tmp, dest, "", 0o755); err != nil {
		t.Fatalf("installTmp: %v", err)
	}

	want := []string{"sync-file", "rename", "sync-dir"}
	if len(rec.order) != len(want) {
		t.Fatalf("durability sequence = %v, want %v", rec.order, want)
	}
	for i := range want {
		if rec.order[i] != want[i] {
			t.Fatalf("durability sequence = %v, want %v", rec.order, want)
		}
	}
	if fi, err := os.Stat(dest); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("installed mode = %v, %v; want 0755", fi.Mode(), err)
	}
}

// TestInstallTmpLeavesTheDestinationOnAFailedSync: a failed fsync must refuse the
// install BEFORE the rename, so the destination keeps its previous content
// instead of being replaced by a file whose data never reached the disk.
//
// MUTATION: ignore the Sync error -> red, because the destination is replaced.
func TestInstallTmpLeavesTheDestinationOnAFailedSync(t *testing.T) {
	deps, _ := withAssetsFS(t, errors.New("injected sync failure"))
	dir := t.TempDir()
	tmp := filepath.Join(dir, "member.tmp")
	if err := os.WriteFile(tmp, []byte("new"), 0o600); err != nil {
		t.Fatalf("seed tmp: %v", err)
	}
	dest := filepath.Join(dir, "member")
	if err := os.WriteFile(dest, []byte("old"), 0o644); err != nil {
		t.Fatalf("seed dest: %v", err)
	}

	if err := deps.InstallTmp(tmp, dest, "", 0o755); err == nil {
		t.Fatal("installTmp succeeded with a failing fsync")
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read dest: %v", err)
	}
	if string(got) != "old" {
		t.Errorf("destination = %q after a failed sync, want the old content", got)
	}
	if _, err := os.Stat(tmp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a failed install left the temp member behind: %v", err)
	}
}

// TestAssetsInstallSymlinkSyncsTheDirectory: the temp-link + rename pair is
// already atomic (assets has done that since the fetch landed); what this pins
// is that the directory metadata reaches the disk afterwards.
//
// MUTATION: drop the directory Sync -> red (no "sync-dir").
func TestAssetsInstallSymlinkSyncsTheDirectory(t *testing.T) {
	deps, rec := withAssetsFS(t, nil)
	dir := t.TempDir()
	linkPath := filepath.Join(dir, "vmlinux.container")
	if err := deps.InstallSymlink(linkPath, "vmlinux-6.18.62-211", false); err != nil {
		t.Fatalf("installSymlink: %v", err)
	}
	want := []string{"rename", "sync-dir"}
	if len(rec.order) != len(want) {
		t.Fatalf("durability sequence = %v, want %v", rec.order, want)
	}
	for i := range want {
		if rec.order[i] != want[i] {
			t.Fatalf("durability sequence = %v, want %v", rec.order, want)
		}
	}
}
