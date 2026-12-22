package fetch

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
)

// AssetsFSFuncs is the filesystem seam the installer's two commit points go
// through: the archive rename in ensureArchive, the member rename in InstallTmp,
// and the link rename in InstallSymlink.
//
// IT EXISTS FOR THE DURABILITY CLAIM. Each of those is "write temp, fsync, rename,
// fsync the directory"; a unit test cannot lose power, so the only thing it can
// prove is that the syncs happen in that order — and on a real *os.File there is
// nothing to observe. The defaults are the os implementations.
type AssetsFSFuncs struct {
	SyncFile func(f *os.File) error
	SyncDir  func(path string) error
	Rename   func(oldpath, newpath string) error
	Chmod    func(name string, mode os.FileMode) error
}

// defaultAssetsFS is the production filesystem implementation.
func defaultAssetsFS() AssetsFSFuncs {
	return AssetsFSFuncs{
		SyncFile: func(f *os.File) error { return f.Sync() },
		SyncDir:  SyncDirReal,
		Rename:   os.Rename,
		Chmod:    os.Chmod,
	}
}

// fs resolves the filesystem dependency, filling any nil hook with the real os
// implementation so a partial test struct still works.
func (d Deps) fs() AssetsFSFuncs {
	def := defaultAssetsFS()
	if d.FS == nil {
		return def
	}
	out := *d.FS
	if out.SyncFile == nil {
		out.SyncFile = def.SyncFile
	}
	if out.SyncDir == nil {
		out.SyncDir = def.SyncDir
	}
	if out.Rename == nil {
		out.Rename = def.Rename
	}
	if out.Chmod == nil {
		out.Chmod = def.Chmod
	}
	return out
}

// SyncDirReal fsyncs a DIRECTORY, which is what makes the rename durable: the new
// name lives in that directory, and without the sync a power loss can revert the
// rename even though the file's blocks were synced. EINVAL and ENOTSUP are
// ignored: a filesystem that cannot sync a directory loses that durability and
// nothing else, and failing the install there would be worse.
func SyncDirReal(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	serr := d.Sync()
	cerr := d.Close()
	if serr != nil && !errors.Is(serr, syscall.EINVAL) && !errors.Is(serr, syscall.ENOTSUP) {
		return serr
	}
	return cerr
}

// commitFile makes the file at path durable and the directory entry that names it:
// the file is fsync'd, then its directory is fsync'd. It is the shared "the bytes
// and the name have landed" step for the three renames in this package.
func (d Deps) commitFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	fs := d.fs()
	if err := fs.SyncFile(f); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return fs.SyncDir(filepath.Dir(path))
}

// commitTmpFile fsyncs a temp file BEFORE it is renamed, which is the half that
// makes the rename safe: the name only ever points at data that has reached the
// disk.
func (d Deps) commitTmpFile(tmp string) error {
	f, err := os.OpenFile(tmp, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	serr := d.fs().SyncFile(f)
	cerr := f.Close()
	if serr != nil {
		return serr
	}
	return cerr
}

// InstallTmp verifies a temp file against its pin (when one exists), makes it
// durable, and renames it into place. A mismatch removes the temp and refuses, so
// a corrupted extraction never reaches the destination.
func (d Deps) InstallTmp(tmp, dest, want string, mode os.FileMode) error {
	committed := false
	defer func() {
		if !committed {
			os.Remove(tmp)
		}
	}()
	if want != "" {
		if _, err := VerifyFileSHA256(tmp, want); err != nil {
			return err
		}
	}
	fs := d.fs()
	if err := fs.Chmod(tmp, mode); err != nil {
		return fmt.Errorf("chmod %s: %w", tmp, err)
	}
	if err := d.commitTmpFile(tmp); err != nil {
		return fmt.Errorf("fsync %s: %w", tmp, err)
	}
	if err := fs.Rename(tmp, dest); err != nil {
		return fmt.Errorf("install %s: %w", dest, err)
	}
	committed = true
	if err := fs.SyncDir(filepath.Dir(dest)); err != nil {
		return fmt.Errorf("fsync %s: %w", filepath.Dir(dest), err)
	}
	return nil
}

// InstallTmp is InstallTmp with the production dependencies.
func InstallTmp(tmp, dest, want string, mode os.FileMode) error {
	return Deps{}.InstallTmp(tmp, dest, want, mode)
}

// symlinkTempSeq makes temp link names unique within this process; the pid
// keeps concurrent processes apart.
var symlinkTempSeq atomic.Uint64

func tempLinkPath(linkPath string) string {
	n := symlinkTempSeq.Add(1)
	return filepath.Join(filepath.Dir(linkPath),
		fmt.Sprintf(".%s.link-%d-%d", filepath.Base(linkPath), os.Getpid(), n))
}

// InstallSymlink creates linkPath -> target atomically (temp name, then rename)
// or leaves an existing correct link alone. The directory is fsync'd after the
// rename so the new NAME is durable, not only the target it points at.
//
// The temp link is created directly with symlink(2) at a unique non-existent
// name, retrying on EEXIST; an unrelated entry at any other name is never
// removed, and only this call's own temp link is cleaned up on failure.
func (d Deps) InstallSymlink(linkPath, target string, force bool) error {
	if !force {
		if got, err := os.Readlink(linkPath); err == nil && got == target {
			return nil
		}
	}
	dir := filepath.Dir(linkPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	var tmp string
	var err error
	const maxAttempts = 100
	for i := 0; i < maxAttempts; i++ {
		tmp = tempLinkPath(linkPath)
		err = os.Symlink(target, tmp)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("create symlink %s: %w", linkPath, err)
		}
	}
	if err != nil {
		return fmt.Errorf("create symlink %s: %w", linkPath, err)
	}
	fs := d.fs()
	if err := fs.Rename(tmp, linkPath); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("install symlink %s: %w", linkPath, err)
	}
	if err := fs.SyncDir(dir); err != nil {
		return fmt.Errorf("fsync %s: %w", dir, err)
	}
	return nil
}

// InstallSymlink is InstallSymlink with the production dependencies.
func InstallSymlink(linkPath, target string, force bool) error {
	return Deps{}.InstallSymlink(linkPath, target, force)
}
