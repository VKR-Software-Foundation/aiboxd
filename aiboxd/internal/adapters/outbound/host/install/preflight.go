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
// regular file, which an upgrade preserves. It reports whether a valid config
// already exists.
func preflightConfig(opts *Opts, stderr io.Writer) (bool, int) {
	full := opts.Under(filepath.Join(opts.ConfigDir, "config.toml"))
	fi, err := opts.fs().Lstat(full)
	if errors.Is(err, os.ErrNotExist) {
		return false, ExitOK
	}
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: stat %s: %v\n", full, err)
		return false, ExitFail
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		target, serr := os.Stat(full)
		if serr != nil {
			fmt.Fprintf(stderr, "aiboxd install: %s is a dangling symlink: %v\n", full, serr)
			return false, ExitFail
		}
		fi = target
	}
	if !fi.Mode().IsRegular() {
		fmt.Fprintf(stderr, "aiboxd install: %s exists but is not a regular file (mode %v)\n", full, fi.Mode())
		return false, ExitFail
	}
	f, err := os.Open(full)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %s exists but is not readable: %v\n", full, err)
		return false, ExitFail
	}
	f.Close()
	return true, ExitOK
}
