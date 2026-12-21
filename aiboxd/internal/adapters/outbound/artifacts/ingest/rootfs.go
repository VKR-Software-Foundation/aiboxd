package ingest

import (
	"errors"
	"fmt"
	"strings"
	"syscall"
)

// openDirPath opens the directory at rel beneath tree, creating missing
// components when create is true. Every component is opened with
// O_DIRECTORY|O_NOFOLLOW, so a symlink at any component (including the final
// one) is refused rather than followed. The returned descriptor must be closed
// by the caller.
//
// A path-based MkdirAll/Chown would follow a symlink planted by an image layer
// (for example /etc -> /tmp or /vercel -> /tmp) out of the staging tree and
// mutate host state; walking components with openat keeps every operation
// beneath tree.
func openDirPath(tree, rel string, create bool) (int, error) {
	rootFd, err := syscall.Open(tree, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	cur := rootFd
	for _, part := range strings.Split(rel, "/") {
		if part == "" || part == "." {
			continue
		}
		next, err := openDirComponent(cur, part, create)
		if err != nil {
			_ = syscall.Close(cur)
			return -1, err
		}
		_ = syscall.Close(cur)
		cur = next
	}
	return cur, nil
}

// openDirComponent opens one component under parent, creating it when missing
// and create is true. O_NOFOLLOW makes a symlink component fail with ELOOP
// instead of resolving it.
func openDirComponent(parent int, name string, create bool) (int, error) {
	flags := syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	fd, err := syscall.Openat(parent, name, flags, 0)
	if err == nil {
		return fd, nil
	}
	if !errors.Is(err, syscall.ENOENT) || !create {
		return -1, describeDirError(name, err)
	}
	if merr := syscall.Mkdirat(parent, name, 0o755); merr != nil && !errors.Is(merr, syscall.EEXIST) {
		return -1, merr
	}
	fd, err = syscall.Openat(parent, name, flags, 0)
	if err != nil {
		return -1, describeDirError(name, err)
	}
	return fd, nil
}

func describeDirError(name string, err error) error {
	if errors.Is(err, syscall.ELOOP) {
		return fmt.Errorf("%s is a symlink, refusing to follow it", name)
	}
	return err
}

// openResolvconfAt opens base inside dirFd as a regular file without following
// a symlink. A symlink at base itself is unlinked and replaced (the existing
// image contract); a symlink in a parent component is refused by openDirPath
// before this is called.
func openResolvconfAt(dirFd int, base string) (int, error) {
	flags := syscall.O_WRONLY | syscall.O_CREAT | syscall.O_TRUNC | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	for attempts := 0; ; attempts++ {
		fd, err := syscall.Openat(dirFd, base, flags, uint32(resolvconfMode))
		if err == nil {
			return fd, nil
		}
		if !errors.Is(err, syscall.ELOOP) || attempts > 0 {
			return -1, err
		}
		// Unlinkat removes the LINK, never the target, then the O_NOFOLLOW
		// open retry creates a fresh regular file at the path.
		if uerr := syscall.Unlinkat(dirFd, base); uerr != nil {
			return -1, uerr
		}
	}
}
