//go:build linux

package artifacts

import (
	"errors"
	"syscall"
	"unsafe"
)

// The ONE xattr syscall this store needs, declared here because the stdlib's
// syscall package exposes none and golang.org/x/sys is only an INDIRECT
// dependency (go.mod:34): using it directly would make it a direct dependency,
// which this change does not do.
//
// Only removal is needed. Nothing enumerates attributes, because the scope is one
// named attribute (securityCapabilityXattr) rather than a namespace — enumerating
// would either widen the removal silently or add a failure mode (EPERM on a host
// SELinux label) that has nothing to do with the image.
const sysLremovexattr = 197

// removeXattr removes one attribute from path WITHOUT following a symlink.
//
// The l-prefixed call is deliberate: a link's attributes are its own, and its
// target is visited separately by the walk.
func removeXattr(path, name string) error {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	n, err := syscall.BytePtrFromString(name)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall(sysLremovexattr,
		uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(n)), 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// isNoAttr reports ENODATA, the "there is nothing to remove" answer, which for a
// removal step is the goal state.
func isNoAttr(err error) bool { return errors.Is(err, syscall.ENODATA) }

// isXattrUnsupported reports the errnos meaning "this filesystem has no xattr
// support", also a goal state for a step whose purpose is that no privileged
// attribute exists.
func isXattrUnsupported(err error) bool {
	return errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP)
}
