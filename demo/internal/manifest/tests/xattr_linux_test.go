//go:build linux

package tests

import "golang.org/x/sys/unix"

func setxattrRaw(p, name string, value []byte) error {
	return unix.Setxattr(p, name, value, 0)
}
