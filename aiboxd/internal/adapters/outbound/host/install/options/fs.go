package options

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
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
// Nothing outside this file may call the os writing calls or write/chmod a file
// handle directly: a write that bypasses the seam is a write no test can make
// fail, and "a failed install leaves nothing behind" would then be untestable.
// internal/adapters/outbound/host/install/tests enforces that with an AST walk
// over this package's own source.
type FSOps struct {
	CreateTemp   func(dir, pattern string) (*os.File, error)
	SyncFile     func(f *os.File) error
	CloseFile    func(f *os.File) error
	WriteFile    func(f *os.File, body string) error
	Chmod        func(f *os.File, mode os.FileMode) error
	Fchown       func(f *os.File, uid, gid int) error
	Fstat        func(f *os.File) (os.FileInfo, error)
	OpenNoFollow func(path string) (*os.File, error)
	Owner        func(fi os.FileInfo) (int, bool)
	Open         func(path string) (*os.File, error)
	// Copy is the plain copy. A custom Copy owns its own progress: supply
	// CopyProgress to report bytes, or progress stays off (the installer will
	// not synthesize a single end-of-copy jump).
	Copy func(dst, src *os.File) (int64, error)
	// CopyProgress is Copy with a progress renderer wrapping the source.
	CopyProgress func(dst, src *os.File, progress *fetch.Progress) (int64, error)
	Rename       func(oldpath, newpath string) error
	SyncDir      func(path string) error
	Symlink      func(target, linkPath string) error
	Remove       func(path string) error
	MkdirAll     func(path string, perm os.FileMode) error
	Lstat        func(path string) (os.FileInfo, error)
	Writable     func(path string) error
}

// defaultFSOps is the production filesystem implementation.
func defaultFSOps() FSOps {
	return FSOps{
		CreateTemp: os.CreateTemp,
		SyncFile:   func(f *os.File) error { return f.Sync() },
		CloseFile:  func(f *os.File) error { return f.Close() },
		WriteFile: func(f *os.File, body string) error {
			_, err := f.WriteString(body)
			return err
		},
		Chmod:  func(f *os.File, mode os.FileMode) error { return f.Chmod(mode) },
		Fchown: func(f *os.File, uid, gid int) error { return f.Chown(uid, gid) },
		Fstat:  func(f *os.File) (os.FileInfo, error) { return f.Stat() },
		OpenNoFollow: func(path string) (*os.File, error) {
			return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		},
		Owner: func(fi os.FileInfo) (int, bool) {
			st, ok := fi.Sys().(*syscall.Stat_t)
			if !ok || st == nil {
				return 0, false
			}
			return int(st.Uid), true
		},
		Open: os.Open,
		Copy: func(dst, src *os.File) (int64, error) { return io.Copy(dst, src) },
		CopyProgress: func(dst, src *os.File, progress *fetch.Progress) (int64, error) {
			if progress == nil {
				return io.Copy(dst, src)
			}
			return io.Copy(dst, progress.Reader(src))
		},
		Rename:   os.Rename,
		SyncDir:  syncDirReal,
		Symlink:  os.Symlink,
		Remove:   os.Remove,
		MkdirAll: os.MkdirAll,
		Lstat:    os.Lstat,
		Writable: writableReal,
	}
}

// fs resolves the filesystem dependency, filling any nil hook with the real os
// implementation so a partial test struct still works.
func ResolveFS(o *Opts) FSOps {
	def := defaultFSOps()
	if o.FS == nil {
		return def
	}
	out := *o.FS
	customCopy := out.Copy != nil
	if out.CreateTemp == nil {
		out.CreateTemp = def.CreateTemp
	}
	if out.SyncFile == nil {
		out.SyncFile = def.SyncFile
	}
	if out.CloseFile == nil {
		out.CloseFile = def.CloseFile
	}
	if out.WriteFile == nil {
		out.WriteFile = def.WriteFile
	}
	if out.Chmod == nil {
		out.Chmod = def.Chmod
	}
	if out.Fchown == nil {
		out.Fchown = def.Fchown
	}
	if out.Fstat == nil {
		out.Fstat = def.Fstat
	}
	if out.OpenNoFollow == nil {
		out.OpenNoFollow = def.OpenNoFollow
	}
	if out.Owner == nil {
		out.Owner = def.Owner
	}
	if out.Open == nil {
		out.Open = def.Open
	}
	if out.Copy == nil {
		out.Copy = def.Copy
	}
	if out.CopyProgress == nil {
		if customCopy {
			copyFn := out.Copy
			out.CopyProgress = func(dst, src *os.File, progress *fetch.Progress) (int64, error) {
				return copyFn(dst, src)
			}
		} else {
			out.CopyProgress = def.CopyProgress
		}
	}
	if out.Rename == nil {
		out.Rename = def.Rename
	}
	if out.SyncDir == nil {
		out.SyncDir = def.SyncDir
	}
	if out.Symlink == nil {
		out.Symlink = def.Symlink
	}
	if out.Remove == nil {
		out.Remove = def.Remove
	}
	if out.MkdirAll == nil {
		out.MkdirAll = def.MkdirAll
	}
	if out.Lstat == nil {
		out.Lstat = def.Lstat
	}
	if out.Writable == nil {
		out.Writable = def.Writable
	}
	return out
}

// writableReal reports whether path (or its nearest existing ancestor when the
// path does not exist yet) can be created in. access(2) returns EROFS on a
// read-only filesystem even for root, which is how an install detects that
// /usr is immutable before writing a unit or config that names a tree there.
func writableReal(path string) error {
	p := filepath.Clean(path)
	for {
		fi, err := os.Stat(p)
		if err == nil {
			if !fi.IsDir() {
				return fmt.Errorf("%s exists and is not a directory", p)
			}
			return syscall.Access(p, 2)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return err
		}
		p = parent
	}
}

// writeString routes a string body write through the resolved seam.
func WriteBody(fs FSOps, f *os.File, body string) error {
	return fs.WriteFile(f, body)
}

// chmodFile routes the mode change through the resolved seam.
func ChmodFile(fs FSOps, f *os.File, mode os.FileMode) error {
	return fs.Chmod(f, mode)
}

// syncDirReal fsyncs a DIRECTORY, which is what makes a rename durable: the new
// name lives in that directory's data, and without the sync a power loss can
// revert the rename even though the file's own blocks were synced.
//
// EINVAL and ENOTSUP are ignored on purpose. Some filesystems (and every non-Linux
// target) refuse fsync on a directory; refusing the whole install there would be
// worse than losing the rename's durability on a filesystem that cannot provide
// it. Every other error is returned, because that one means the directory is
// broken rather than merely incapable.
func syncDirReal(path string) error {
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
