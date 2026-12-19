package manifest

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// listXattrs reads the entry's own xattrs. It never follows symlinks: a layer
// carries a link's attributes, and a dangling link must not be resolved.
func listXattrs(p string) (map[string]string, error) {
	list := unix.Llistxattr
	get := unix.Lgetxattr
	sz, err := list(p, nil)
	if err != nil {
		if err == unix.ENOTSUP || err == unix.EPERM || err == unix.EACCES || err == unix.ENODATA {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("listxattr %s: %w", p, err)
	}
	if sz == 0 {
		return map[string]string{}, nil
	}
	names := make([]byte, sz)
	sz, err = list(p, names)
	if err != nil {
		return nil, fmt.Errorf("listxattr %s: %w", p, err)
	}
	out := map[string]string{}
	start := 0
	for i := 0; i < sz; i++ {
		if names[i] != 0 {
			continue
		}
		name := string(names[start:i])
		start = i + 1
		if name == "" {
			continue
		}
		nsz, err := get(p, name, nil)
		if err != nil {
			return nil, fmt.Errorf("getxattr size %s %s: %w", p, name, err)
		}
		buf := make([]byte, nsz)
		if nsz > 0 {
			rsz, err := get(p, name, buf)
			if err != nil {
				return nil, fmt.Errorf("getxattr %s %s: %w", p, name, err)
			}
			buf = buf[:rsz]
		}
		out[name] = string(buf)
	}
	return out, nil
}

// FromTree walks root and builds a manifest. Paths are relative to root.
func FromTree(root string) (*Manifest, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	m := &Manifest{}
	err = filepath.WalkDir(abs, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(abs, p)
		if err != nil {
			return err
		}
		if rel == "." {
			rel = "/"
		}
		info, err := os.Lstat(p)
		if err != nil {
			return err
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return fmt.Errorf("no stat_t for %s", p)
		}
		e := Entry{
			Path:   rel,
			Mode:   uint32(st.Mode),
			UID:    st.Uid,
			GID:    st.Gid,
			Nlink:  uint64(st.Nlink),
			Size:   st.Size,
			Type:   TypeFromMode(uint32(st.Mode)),
			Xattrs: map[string]string{},
			// blocks is in 512-byte units on Linux
			Allocated: st.Blocks * 512,
		}
		if e.Type == "symlink" {
			t, err := os.Readlink(p)
			if err != nil {
				return err
			}
			e.LinkTarget = t
		}
		if e.Type == "fifo" || e.Type == "block" || e.Type == "char" || e.Type == "socket" {
			e.Size = 0
			e.Allocated = 0
		}
		x, err := listXattrs(p)
		if err != nil {
			return err
		}
		for k, v := range x {
			e.Xattrs[k] = printable(v)
		}
		m.Add(e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.Sort()
	return m, nil
}

// printable makes binary xattr payloads (e.g. security.capability) stable text.
func printable(v string) string {
	ok := true
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c < 0x20 || c > 0x7e {
			ok = false
			break
		}
	}
	if ok {
		return "str:" + v
	}
	return fmt.Sprintf("hex:%x", []byte(v))
}
