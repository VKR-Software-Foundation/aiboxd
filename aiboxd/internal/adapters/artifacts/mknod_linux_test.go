//go:build linux

package artifacts

import (
	"syscall"
)

// mknodChar creates a character device node at path, major:minor, with the given
// permission bits.
//
// It exists so TestIngestRefusesCharDevice can build the node where containerd
// would have built it. It is a test helper (file name `_test.go`) and uses the
// stdlib's syscall.Mknod, so nothing is added to the production build and no
// dependency is added to go.mod.
func mknodChar(path string, major, minor uint32, perm uint32) error {
	return syscall.Mknod(path, syscall.S_IFCHR|perm, int(mkdev(major, minor)))
}

// mkdev encodes major:minor as a Linux dev_t (glibc's gnu_dev_makedev): minor
// bits 0-7 and 20-31, major bits 8-19 and 32-63.
func mkdev(major, minor uint32) uint64 {
	return uint64(minor&0xff) | uint64(major&0xfff)<<8 |
		uint64(minor&^0xff)<<12 | uint64(major&^0xfff)<<32
}
