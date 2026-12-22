package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// runtimeDirs are the directories the daemon needs under its state directory:
// the state root itself, the jail base and the cache directory.
func runtimeDirs(opts *Opts) []string {
	stateDir := resolvedStateDir(opts)
	return []string{
		stateDir,
		filepath.Join(stateDir, "jail"),
		filepath.Join(stateDir, "cache"),
	}
}

// validateRuntimeDirs refuses a runtime target that already exists as a
// non-directory, and (under DESTDIR) a symlinked parent component, before any
// write. Install-only: plain uninstall leaves the state tree alone.
func validateRuntimeDirs(opts *Opts) error {
	dirs := runtimeDirs(opts)
	if opts.DestDir != "" {
		root, err := os.OpenRoot(filepath.Clean(opts.DestDir))
		if errors.Is(err, os.ErrNotExist) {
			root = nil
		} else if err != nil {
			return err
		}
		if root != nil {
			defer root.Close()
			for _, dir := range dirs {
				rel, rerr := filepath.Rel(filepath.Clean(opts.DestDir), opts.Under(dir))
				if rerr != nil {
					return rerr
				}
				if err := rejectSymlinkComponents(root, rel); err != nil {
					return err
				}
			}
		}
	}
	fs := opts.fs()
	if opts.DestDir == "" {
		for _, dir := range dirs {
			if err := rejectSymlinkPathComponents(fs, dir); err != nil {
				return err
			}
		}
	}
	for _, dir := range dirs {
		full := opts.Under(dir)
		fi, err := fs.Lstat(full)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("stat runtime directory %s: %w", full, err)
		}
		if !fi.IsDir() {
			return fmt.Errorf("runtime directory %s exists but is not a directory (mode %v)", full, fi.Mode())
		}
	}
	return nil
}

// rejectSymlinkPathComponents refuses any symlinked component of an absolute
// live path, walking from "/" with Lstat so the link is never followed.
func rejectSymlinkPathComponents(fs FSOps, p string) error {
	clean := filepath.Clean(p)
	parts := strings.Split(strings.TrimPrefix(clean, string(filepath.Separator)), string(filepath.Separator))
	cur := string(filepath.Separator)
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		fi, err := fs.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("stat %s: %w", cur, err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s is a symlink; refusing to use it as a runtime directory component", cur)
		}
	}
	return nil
}

// createRuntimeDirs creates the state, jail and cache directories (mode 0755)
// through the filesystem seam.
func createRuntimeDirs(opts *Opts) error {
	fs := opts.fs()
	for _, dir := range runtimeDirs(opts) {
		full := opts.Under(dir)
		if err := fs.MkdirAll(full, 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", full, err)
		}
	}
	return nil
}
