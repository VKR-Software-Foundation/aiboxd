package tests

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// TestInstallSymlinkUsesUniqueTempName: the temp link must not reuse the fixed
// `.<base>.link` path, because an unrelated entry there (or a concurrent fetch)
// would make the replacement fail or clobber it.
//
// MUTATION: fixed temp name -> red, because the non-empty directory at that name
// blocks the symlink.
func TestInstallSymlinkUsesUniqueTempName(t *testing.T) {
	deps := fetch.Deps{Arch: "amd64"}
	dir := t.TempDir()
	linkPath := filepath.Join(dir, "vmlinux.container")
	fixed := filepath.Join(dir, ".vmlinux.container.link")
	if err := os.MkdirAll(filepath.Join(fixed, "keep"), 0o755); err != nil {
		t.Fatalf("seed colliding entry: %v", err)
	}

	if err := deps.InstallSymlink(linkPath, "vmlinux-6.18.62-211", false); err != nil {
		t.Fatalf("InstallSymlink with an unrelated entry at the old fixed temp name: %v", err)
	}
	if target, err := os.Readlink(linkPath); err != nil || target != "vmlinux-6.18.62-211" {
		t.Errorf("symlink target = %q, %v; want vmlinux-6.18.62-211", target, err)
	}
	if _, err := os.Stat(filepath.Join(fixed, "keep")); err != nil {
		t.Errorf("InstallSymlink removed an unrelated path at the old fixed temp name: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".vmlinux.container.link-") {
			t.Errorf("InstallSymlink left its temp link behind: %s", e.Name())
		}
	}
}

// TestInstallSymlinkRemovesOnlyItsOwnTempOnRenameFailure: a failed rename must
// clean up the temp link it created and leave an unrelated entry at the old
// fixed temp name untouched.
//
// MUTATION: remove the shared fixed path -> red, because the unrelated file is
// deleted.
func TestInstallSymlinkRemovesOnlyItsOwnTempOnRenameFailure(t *testing.T) {
	dir := t.TempDir()
	linkPath := filepath.Join(dir, "vmlinux.container")
	fixed := filepath.Join(dir, ".vmlinux.container.link")
	if err := os.WriteFile(fixed, []byte("unrelated"), 0o644); err != nil {
		t.Fatalf("seed unrelated entry: %v", err)
	}
	deps := fetch.Deps{Arch: "amd64", FS: &fetch.AssetsFSFuncs{
		Rename: func(oldpath, newpath string) error {
			return errors.New("injected rename failure")
		},
	}}

	if err := deps.InstallSymlink(linkPath, "vmlinux-6.18.62-211", false); err == nil {
		t.Fatal("InstallSymlink succeeded with a failing rename")
	}
	if got, err := os.ReadFile(fixed); err != nil || string(got) != "unrelated" {
		t.Errorf("unrelated entry at old fixed temp name changed: %q, %v", got, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".vmlinux.container.link-") {
			t.Errorf("failed InstallSymlink left its temp link behind: %s", e.Name())
		}
	}
}

// TestInstallSymlinkConcurrentInstallsDoNotClobberEachOther: concurrent fetches
// replacing the same link must each use their own temp link, all succeed, and
// leave the destination pointing at one of the installed targets.
//
// MUTATION: shared fixed temp name -> red, because concurrent Remove/Symlink/
// Rename calls fail or remove each other's temp link.
func TestInstallSymlinkConcurrentInstallsDoNotClobberEachOther(t *testing.T) {
	deps := fetch.Deps{Arch: "amd64"}
	dir := t.TempDir()
	linkPath := filepath.Join(dir, "vmlinux.container")
	const workers = 16
	targets := make(map[string]bool, workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		target := fmt.Sprintf("vmlinux-%d", i)
		targets[target] = true
		wg.Add(1)
		go func(target string) {
			defer wg.Done()
			errs <- deps.InstallSymlink(linkPath, target, true)
		}(target)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent InstallSymlink: %v", err)
		}
	}
	got, err := os.Readlink(linkPath)
	if err != nil {
		t.Fatalf("readlink: %v", err)
	}
	if !targets[got] {
		t.Errorf("symlink target = %q, want one of the installed targets", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".vmlinux.container.link-") {
			t.Errorf("concurrent install left temp link behind: %s", e.Name())
		}
	}
}
