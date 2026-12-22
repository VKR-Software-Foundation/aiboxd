package host

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// ficloneIoctl is Linux's FICLONE ioctl (_IOW(0x94, 9, int)).
const ficloneIoctl = 0x40049409

// ErrReflinkUnsupported is returned when the cache dir's filesystem cannot
// reflink. It is deliberately distinct from an I/O failure: an unsupported
// filesystem has a named remedy (Btrfs or XFS with reflink=1), while a
// permission or read-only error does not.
var ErrReflinkUnsupported = errors.New("filesystem does not support reflink")

// IsUnsupportedReflinkErrno reports whether errno from a clone attempt means
// the filesystem refuses reflink rather than failing for an unrelated reason.
func IsUnsupportedReflinkErrno(errno syscall.Errno) bool {
	// ENOTSUP is an alias of EOPNOTSUPP on Linux, so it is covered here.
	return errno == syscall.EOPNOTSUPP || errno == syscall.EINVAL ||
		errno == syscall.EXDEV || errno == syscall.ENOSYS
}

// ReflinkUnsupportedError formats the operator-facing message for dir. It names
// the directory, the supported filesystems and the fact that the daemon falls
// back to full copies instead of refusing startup.
func ReflinkUnsupportedError(dir string, cause error) error {
	return fmt.Errorf("%w: cache dir %s is not on a reflink-capable filesystem (%v). "+
		"The daemon will fall back to full copies of per-sandbox disks. "+
		"Put -cache-dir on Btrfs, or on XFS with reflink=1; ext4, overlayfs and tmpfs "+
		"do not support reflink", ErrReflinkUnsupported, dir, cause)
}

// ProbeReflink verifies that dir's filesystem supports reflink by cloning a
// small temp source file into a temp destination with FICLONE. The temp files
// are removed on every path.
func ProbeReflink(dir string) error { return ProbeReflinkWith(dir, ficloneClone) }

// ProbeReflinkWith is ProbeReflink with the clone operation injected. clone
// receives an open source file and an empty destination file created in dir.
func ProbeReflinkWith(dir string, clone func(src, dst *os.File) error) error {
	if dir == "" {
		return errors.New("host: probe reflink: cache dir is empty")
	}
	src, err := os.CreateTemp(dir, ".aiboxd-reflink-src-*")
	if err != nil {
		return fmt.Errorf("host: probe reflink in cache dir %s: create source file: %w", dir, err)
	}
	srcName := src.Name()
	defer os.Remove(srcName)
	defer src.Close()

	if _, err := src.Write(make([]byte, 4096)); err != nil {
		return fmt.Errorf("host: probe reflink in cache dir %s: write source file: %w", dir, err)
	}

	dst, err := os.CreateTemp(dir, ".aiboxd-reflink-dst-*")
	if err != nil {
		return fmt.Errorf("host: probe reflink in cache dir %s: create destination file: %w", dir, err)
	}
	dstName := dst.Name()
	defer os.Remove(dstName)
	defer dst.Close()

	if err := clone(src, dst); err != nil {
		var errno syscall.Errno
		if errors.As(err, &errno) && IsUnsupportedReflinkErrno(errno) {
			return ReflinkUnsupportedError(dir, err)
		}
		return fmt.Errorf("host: probe reflink in cache dir %s: clone probe files: %w", dir, err)
	}
	return nil
}

func ficloneClone(src, dst *os.File) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, dst.Fd(), ficloneIoctl, src.Fd())
	if errno != 0 {
		return errno
	}
	return nil
}
