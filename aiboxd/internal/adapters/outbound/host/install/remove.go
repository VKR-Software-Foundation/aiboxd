package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// purgePaths is what -purge adds: config.toml, the state tree and the log file.
func purgePaths(opts *Opts) []string {
	return []string{
		filepath.Join(opts.ConfigDir, "config.toml"),
		resolvedStateDir(opts),
		resolvedLogFile(opts),
	}
}

// removeStagedTarget removes full under the DESTDIR root, never following links.
func removeStagedTarget(opts *Opts, root *os.Root, full string, recursive bool) (bool, error) {
	if root == nil {
		if !recursive {
			if err := os.Remove(full); err != nil && !errors.Is(err, os.ErrNotExist) {
				return false, err
			}
			return true, nil
		}
		return removeTree(opts, full)
	}
	rel, err := filepath.Rel(filepath.Clean(opts.DestDir), full)
	if err != nil {
		return false, err
	} else if err := rejectSymlinkComponents(root, rel); err != nil {
		return false, err
	}
	if !recursive {
		if err := root.Remove(rel); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		return true, nil
	}
	return removeInRoot(opts, root, rel)
}

// rejectSymlinkComponents refuses a symlinked parent component in rel.
func rejectSymlinkComponents(root *os.Root, rel string) error {
	parts := strings.Split(rel, string(filepath.Separator))
	for i := 1; i < len(parts); i++ {
		p := filepath.Join(parts[:i]...)
		if fi, err := root.Lstat(p); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		} else if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink; refusing to traverse under DESTDIR", p)
		}
	}
	return nil
}

// removeTree removes path recursively via opened roots, never following symlinks.
func removeTree(opts *Opts, path string) (bool, error) {
	parent, err := os.OpenRoot(filepath.Dir(path))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer parent.Close()
	return removeInRoot(opts, parent, filepath.Base(path))
}

// sameFile is the identity check removeInRoot uses against directory swaps.
func sameFile(opts *Opts, a, b os.FileInfo) bool {
	if opts != nil && opts.SameFile != nil {
		return opts.SameFile(a, b)
	}
	return os.SameFile(a, b)
}

// removeInRoot removes name relative to root, refusing a directory swapped to a link.
func removeInRoot(opts *Opts, root *os.Root, name string) (bool, error) {
	fi, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		return true, nil
	}
	sub, err := root.OpenRoot(name)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer sub.Close()
	opened, err := sub.Lstat(".")
	if err != nil {
		return false, err
	}
	if !sameFile(opts, fi, opened) {
		return false, fmt.Errorf("%s changed while removing: refusing to traverse", name)
	}
	dir, err := sub.Open(".")
	if err != nil {
		return false, err
	}
	entries, err := dir.ReadDir(-1)
	if cerr := dir.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if _, err := removeInRoot(opts, sub, e.Name()); err != nil {
			return false, err
		}
	}
	if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, nil
}
