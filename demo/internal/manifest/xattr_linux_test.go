//go:build linux

package manifest_test

import "golang.org/x/sys/unix"

func setxattrRaw(p, name string, value []byte) error {
	return unix.Setxattr(p, name, value, 0)
}
