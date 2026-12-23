package install

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"aiboxd/internal/adapters/outbound/host/install/options"
	"aiboxd/internal/adapters/outbound/host/install/preflight"
	"aiboxd/internal/adapters/outbound/host/install/systemd"
	"aiboxd/internal/adapters/outbound/host/install/write"
)

// Uninstall removes exactly what install wrote, one path at a time.
func Uninstall(opts *Opts, stdout, stderr io.Writer) int {
	if err := opts.FetchDeps.CheckArch(); err != nil {
		fmt.Fprintf(stderr, "aiboxd uninstall: %v\n", err)
		return ExitFail
	}
	// Resolve ONCE: an unusable record is refused here, and the same value is
	// then validated and used for every removal.
	assetsPrefix := preflight.UninstallAssetsPrefix(opts)
	if err := preflight.ValidateUninstallPaths(opts, assetsPrefix); err != nil {
		fmt.Fprintf(stderr, "aiboxd uninstall: %v\n", err)
		return ExitFail
	}
	if opts.DestDir == "" {
		if code := systemd.DeactivateUnit(opts, stderr); code != ExitOK {
			return code
		}
	}
	var root *os.Root
	if opts.DestDir != "" {
		r, err := os.OpenRoot(filepath.Clean(opts.DestDir))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "aiboxd uninstall: open DESTDIR %s: %v\n", opts.DestDir, err)
			return ExitFail
		}
		if err == nil {
			defer r.Close()
			root = r
		}
	}
	failed := false
	fmt.Fprintln(stdout, "removing the files this command installs (not the asset root itself)")
	for _, p := range options.UninstallPathsFor(opts, assetsPrefix) {
		if _, err := write.RemoveStagedTarget(opts, root, opts.Under(p), false); err != nil {
			fmt.Fprintf(stderr, "aiboxd uninstall: remove %s: %v\n", opts.Under(p), err)
			failed = true
		}
	}
	if opts.Purge {
		for _, p := range options.PurgePaths(opts) {
			full, err := options.PurgeTarget(opts, p)
			if err != nil {
				fmt.Fprintf(stderr, "aiboxd uninstall: %v\n", err)
				failed = true
				continue
			}
			removed, err := write.RemoveStagedTarget(opts, root, full, true)
			if err != nil {
				fmt.Fprintf(stderr, "aiboxd uninstall: purge %s: %v\n", full, err)
				failed = true
				continue
			}
			if removed {
				fmt.Fprintf(stdout, "purged: %s\n", full)
			} else {
				fmt.Fprintf(stdout, "already absent: %s\n", full)
			}
		}
	} else {
		fmt.Fprintf(stdout, "kept on purpose: the daemon's state directory (token, jail), its log file, and %s\n",
			filepath.Join(opts.ConfigDir, "config.toml"))
	}
	if opts.DestDir == "" {
		if code := systemd.ReloadUnit(opts, stderr); code != ExitOK {
			failed = true
		}
	}
	if failed {
		return ExitFail
	}
	return ExitOK
}
