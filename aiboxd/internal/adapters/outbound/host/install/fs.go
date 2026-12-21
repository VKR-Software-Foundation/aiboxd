package install

import (
	"errors"
	"os"
	"syscall"
)

// This file is the FILESYSTEM SEAM every write of an install commits through.
//
// IT EXISTS FOR THE DURABILITY CLAIM. The doc says the destination is fsync'd and
// renamed, but a unit test cannot lose power, so the only thing it CAN prove is
// that the sync calls happen, in order, before the rename — and on a real *os.File
// there is nothing to observe. The seams are the syscalls whose placement is the
// promise; the defaults are the os/Sync implementations, so the binary behaves
// exactly as before.
//
// Nothing outside this file may call the os writing calls directly: a write that
// bypasses the seam is a write no test can make fail, and "a failed install leaves
// nothing behind" would then be untestable. internal/adapters/outbound/host/install/tests enforces
// that with an AST walk over this package's own source.
type FSFuncs struct {
	CreateTemp func(dir, pattern string) (*os.File, error)
	SyncFile   func(f *os.File) error
	CloseFile  func(f *os.File) error
	Rename     func(oldpath, newpath string) error
	SyncDir    func(path string) error
	Symlink    func(target, linkPath string) error
	Remove     func(path string) error
	MkdirAll   func(path string, perm os.FileMode) error
	Lstat      func(path string) (os.FileInfo, error)
}

// FS is the seam an install commits through.
var FS = FSFuncs{
	CreateTemp: os.CreateTemp,
	SyncFile:   func(f *os.File) error { return f.Sync() },
	CloseFile:  func(f *os.File) error { return f.Close() },
	Rename:     os.Rename,
	SyncDir:    SyncDirReal,
	Symlink:    os.Symlink,
	Remove:     os.Remove,
	MkdirAll:   os.MkdirAll,
	Lstat:      os.Lstat,
}

// mkdirAll routes directory creation through the seam, falling back to
// os.MkdirAll for a test seam that only sets the fields it cares about.
func mkdirAll(path string, perm os.FileMode) error {
	if FS.MkdirAll != nil {
		return FS.MkdirAll(path, perm)
	}
	return os.MkdirAll(path, perm)
}

// lstat routes the config-exists probe through the seam, falling back to
// os.Lstat for a test seam that only sets the fields it cares about.
func lstat(path string) (os.FileInfo, error) {
	if FS.Lstat != nil {
		return FS.Lstat(path)
	}
	return os.Lstat(path)
}

// SyncDirReal fsyncs a DIRECTORY, which is what makes a rename durable: the new
// name lives in that directory's data, and without the sync a power loss can
// revert the rename even though the file's own blocks were synced.
//
// EINVAL and ENOTSUP are ignored on purpose. Some filesystems (and every non-Linux
// target) refuse fsync on a directory; refusing the whole install there would be
// worse than losing the rename's durability on a filesystem that cannot provide
// it. Every other error is returned, because that one means the directory is
// broken rather than merely incapable.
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
