package config

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// CopyBackOps is the filesystem seam Stop's copy-back of the jail writable
// commits through.
//
// IT EXISTS FOR THE DURABILITY AND FAILURE CLAIMS. Stop's contract is that the
// guest's writes are published atomically (temp file, fsync, rename) and that a
// failed copy leaves BOTH the host artifact and the jail tree alone. A unit test
// cannot lose power or fill a disk, so the only thing it can prove is that the
// steps happen, in order, and that a failure at any of them is reported rather
// than swallowed — and on a real *os.File there is nothing to observe or fail.
//
// The defaults are the os implementations, so production behaves exactly as a
// hand-written sequence would. Nothing outside the copy-back may call these
// through the seam; the zero value is not usable and must go through
// Config.CopyBack resolved by New.
type CopyBackOps struct {
	// Open opens the source (the jail writable) for reading.
	Open func(path string) (*os.File, error)
	// CreateTemp creates the destination temp file in the host artifact's own
	// directory, so the rename below stays within one filesystem.
	CreateTemp func(dir, pattern string) (*os.File, error)
	// Copy writes the source into the destination.
	Copy func(dst, src *os.File) (int64, error)
	// SyncFile flushes the destination's bytes, BEFORE the rename: the rename is
	// only durable if the file's own blocks already are.
	SyncFile func(f *os.File) error
	// Chmod applies the host artifact's mode to the temp file, before the rename.
	Chmod func(f *os.File, mode os.FileMode) error
	// CloseFile closes a file and reports its error.
	CloseFile func(f *os.File) error
	// Rename publishes the temp file onto the host artifact path, replacing it.
	Rename func(oldpath, newpath string) error
	// SyncDir flushes the host directory, making the rename itself durable.
	SyncDir func(dir string) error
	// Remove deletes a path; it is how a failed attempt cleans up its temp file.
	Remove func(path string) error
	// Stat reads the host artifact's current mode, and whether it exists.
	Stat func(path string) (os.FileInfo, error)
}

// defaultCopyBackOps is the production implementation.
func defaultCopyBackOps() CopyBackOps {
	return CopyBackOps{
		Open:       os.Open,
		CreateTemp: os.CreateTemp,
		Copy:       copyReal,
		SyncFile:   func(f *os.File) error { return f.Sync() },
		Chmod:      func(f *os.File, mode os.FileMode) error { return f.Chmod(mode) },
		CloseFile:  func(f *os.File) error { return f.Close() },
		Rename:     os.Rename,
		SyncDir:    syncDirReal,
		Remove:     os.Remove,
		Stat:       os.Stat,
	}
}

// CopyBack returns the copy-back seam, filling any nil hook with the real os
// implementation so a test can inject ONE failing step.
func (c Config) CopyBack() CopyBackOps {
	def := defaultCopyBackOps()
	ops := c.CopyBackOps
	if ops.Open == nil {
		ops.Open = def.Open
	}
	if ops.CreateTemp == nil {
		ops.CreateTemp = def.CreateTemp
	}
	if ops.Copy == nil {
		ops.Copy = def.Copy
	}
	if ops.SyncFile == nil {
		ops.SyncFile = def.SyncFile
	}
	if ops.Chmod == nil {
		ops.Chmod = def.Chmod
	}
	if ops.CloseFile == nil {
		ops.CloseFile = def.CloseFile
	}
	if ops.Rename == nil {
		ops.Rename = def.Rename
	}
	if ops.SyncDir == nil {
		ops.SyncDir = def.SyncDir
	}
	if ops.Remove == nil {
		ops.Remove = def.Remove
	}
	if ops.Stat == nil {
		ops.Stat = def.Stat
	}
	return ops
}

// copyReal copies the source into the destination.
func copyReal(dst, src *os.File) (int64, error) { return io.Copy(dst, src) }

// syncDirReal fsyncs a directory, which is what makes the rename durable.
//
// EINVAL and ENOTSUP are ignored: some filesystems refuse fsync on a directory,
// and refusing the whole stop there would be worse than losing only the
// rename's durability on a filesystem that cannot provide it. Every other error
// is returned, because that one means the directory is broken rather than
// merely incapable.
func syncDirReal(dir string) error {
	d, err := os.Open(dir)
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
