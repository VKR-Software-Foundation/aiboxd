package install

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// preflightAssets refuses a missing, non-regular or unreadable asset and a
// dangling kernel link before any write, so a failed install leaves nothing
// behind.
func preflightAssets(opts *Opts, stderr io.Writer) int {
	failed := false
	for _, rel := range planAssetsFor(opts) {
		p := filepath.Join(opts.AssetsDir, rel)
		fi, err := os.Lstat(p)
		if err != nil {
			fmt.Fprintf(stderr, "MISSING: %s\n", p)
			failed = true
			continue
		}
		if rel == kernelLinkRel {
			if _, err := os.Stat(p); err != nil {
				fmt.Fprintf(stderr, "MISSING: %s (dangling kernel symlink: %v)\n", p, err)
				failed = true
			}
			continue
		}
		if !fi.Mode().IsRegular() {
			fmt.Fprintf(stderr, "BAD: %s is not a regular file (mode %v)\n", p, fi.Mode())
			failed = true
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			fmt.Fprintf(stderr, "UNREADABLE: %s: %v\n", p, err)
			failed = true
			continue
		}
		f.Close()
	}
	if failed {
		fmt.Fprintf(stderr, "FAILED: the asset tree %s/ is incomplete; run 'aiboxd assets fetch'\n", opts.AssetsDir)
		fmt.Fprintln(stderr, "        (installing a unit now would give systemd a service that cannot start)")
		return ExitFail
	}
	return ExitOK
}

// preflightConfig checks config.toml before any write: absent means it will be
// created; an existing path must resolve (no dangling symlink) to a readable
// regular file, which an upgrade preserves. It reports the existing body and
// whether a valid config already exists.
func preflightConfig(opts *Opts, stderr io.Writer) ([]byte, bool, int) {
	full := opts.Under(filepath.Join(opts.ConfigDir, "config.toml"))
	fi, err := opts.fs().Lstat(full)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, ExitOK
	}
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: stat %s: %v\n", full, err)
		return nil, false, ExitFail
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		target, serr := os.Stat(full)
		if serr != nil {
			fmt.Fprintf(stderr, "aiboxd install: %s is a dangling symlink: %v\n", full, serr)
			return nil, false, ExitFail
		}
		fi = target
	}
	if !fi.Mode().IsRegular() {
		fmt.Fprintf(stderr, "aiboxd install: %s exists but is not a regular file (mode %v)\n", full, fi.Mode())
		return nil, false, ExitFail
	}
	f, err := os.Open(full)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %s exists but is not readable: %v\n", full, err)
		return nil, true, ExitFail
	}
	defer f.Close()
	body, err := io.ReadAll(f)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: read %s: %v\n", full, err)
		return nil, true, ExitFail
	}
	return body, true, ExitOK
}

// resolvedAssetsPrefix is the asset root install and uninstall actually use.
// The default InstalledAssetsDir stays the documented default; when its
// destination is on a read-only filesystem (or otherwise unwritable) it falls
// back to <StateDir>/assets so `aiboxd install` succeeds without extra flags.
// A custom -assets-prefix is never relocated: an unwritable custom target is
// refused in preflightWritable instead.
func resolvedAssetsPrefix(opts *Opts) string {
	if opts.AssetsPrefix != InstalledAssetsDir {
		return opts.AssetsPrefix
	}
	if err := opts.fs().Writable(opts.Under(InstalledAssetsDir)); err == nil {
		return InstalledAssetsDir
	}
	return filepath.Join(resolvedStateDir(opts), "assets")
}

// preflightWritable refuses an unwritable destination directory before any
// write, so a failed install cannot leave a config or unit naming a tree it
// could not create.
func preflightWritable(opts *Opts, assetsPrefix string, stderr io.Writer) int {
	type dest struct{ kind, path string }
	dirs := []dest{
		{"bin directory", filepath.Join(opts.Prefix, "bin")},
		{"unit directory", opts.ResolvedUnitDir()},
		{"config directory", opts.ConfigDir},
		{"assets directory", assetsPrefix},
	}
	for _, d := range runtimeDirs(opts) {
		dirs = append(dirs, dest{"runtime directory", d})
	}
	fs := opts.fs()
	failed := false
	for _, d := range dirs {
		p := opts.Under(d.path)
		if err := fs.Writable(p); err != nil {
			fmt.Fprintf(stderr, "aiboxd install: %s %s is not writable: %v\n", d.kind, p, err)
			failed = true
		}
	}
	if failed {
		fmt.Fprintln(stderr, "FAILED: refusing to install into an unwritable destination; nothing was written")
		return ExitFail
	}
	return ExitOK
}
