package install

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// validateOptsPaths refuses unsafe layout paths and symlinked DESTDIR components.
func validateOptsPaths(opts *Opts) error {
	// An install removes nothing, so it validates the prefix it is about to
	// write, not a record an earlier install left.
	return validateLayoutPaths(opts, opts.AssetsPrefix)
}

// validateUninstallPaths is validateOptsPaths for an UNINSTALL, whose asset
// prefix is the one install RECORDED.
//
// A record that exists but cannot be trusted is a refusal, not a fall back: the
// files install wrote name a tree, and removing from any other tree on a guess is
// exactly the failure the record exists to prevent. The record is read ONCE and
// passed down, so the check and the removals cannot disagree.
func validateUninstallPaths(opts *Opts, assetsPrefix string) error {
	if rec := assetsPrefixRecordAt(opts); rec.err != nil {
		return rec.err
	}
	return validateLayoutPaths(opts, assetsPrefix)
}

// validateLayoutPaths refuses each layout path, and under DESTDIR refuses one
// that escapes it or has a symlinked parent component.
func validateLayoutPaths(opts *Opts, assetsPrefix string) error {
	for _, p := range []struct{ kind, path string }{
		{"prefix", opts.Prefix}, {"unit directory", opts.ResolvedUnitDir()},
		{"config directory", opts.ConfigDir}, {"assets prefix", assetsPrefix},
		{"state directory", resolvedStateDir(opts)}, {"log file", resolvedLogFile(opts)},
	} {
		if opts.DestDir != "" {
			if _, err := opts.purgeTarget(p.path); err != nil {
				return err
			}
		}
		if err := validatePath(p.kind, p.path); err != nil {
			return err
		}
	}
	if opts.DestDir == "" {
		return nil
	}
	paths := uninstallPathsFor(opts, assetsPrefix)
	if opts.Purge {
		paths = append(paths, purgePaths(opts)...)
	}
	root, err := os.OpenRoot(filepath.Clean(opts.DestDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	defer root.Close()
	for _, p := range paths {
		if rel, err := filepath.Rel(filepath.Clean(opts.DestDir), opts.Under(p)); err != nil {
			return err
		} else if err := rejectSymlinkComponents(root, rel); err != nil {
			return err
		}
	}
	return nil
}

// validatePath requires an absolute, clean, non-root, TOML-safe path with no "..".
func validatePath(kind, p string) error {
	if p == "" {
		return fmt.Errorf("%s is empty", kind)
	}
	if !filepath.IsAbs(p) {
		return fmt.Errorf("%s %q must be an absolute path", kind, p)
	}
	if strings.ContainsAny(p, "\"\\") {
		return fmt.Errorf("%s %q contains a quote or backslash and cannot be written into config.toml", kind, p)
	}
	if strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fmt.Errorf("%s %q contains a control character", kind, p)
	}
	if filepath.Clean(p) == string(filepath.Separator) {
		return fmt.Errorf("%s %q must not be the filesystem root", kind, p)
	}
	for _, seg := range strings.Split(p, string(filepath.Separator)) {
		if seg == ".." {
			return fmt.Errorf("%s %q must not contain a \"..\" segment", kind, p)
		}
	}
	if filepath.Clean(p) != p {
		return fmt.Errorf("%s %q must be a clean path", kind, p)
	}
	return nil
}

// purgeTarget resolves p under DESTDIR and refuses a result that leaves it.
func (o *Opts) purgeTarget(p string) (string, error) {
	full := o.Under(p)
	if o.DestDir == "" {
		return full, nil
	}
	root := filepath.Clean(o.DestDir)
	rel, err := filepath.Rel(root, full)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %s escapes DESTDIR %s", p, root)
	}
	return full, nil
}

// uninstallPathsFor is what install wrote (the asset ROOT is excluded), with the
// asset prefix resolved by the CALLER so validation and removal act on one value.
//
// The prefix is the one install RECORDED (see uninstallAssetsPrefix), never a
// fresh writability probe: a /usr that became read-only or writable since the
// install would otherwise move every removal to a tree install never wrote. There
// is deliberately no wrapper that re-reads the record — reading it once in
// Uninstall is what keeps the check and the removals from disagreeing.
func uninstallPathsFor(opts *Opts, assetsPrefix string) []string {
	paths := []string{
		filepath.Join(opts.Prefix, "bin", "aiboxd"),
		filepath.Join(opts.ResolvedUnitDir(), "aiboxd.service"),
		filepath.Join(opts.ConfigDir, "config.toml.example"),
	}
	if filepath.IsAbs(assetsPrefix) && filepath.Clean(assetsPrefix) == assetsPrefix {
		for _, rel := range planAssetsFor(opts) {
			paths = append(paths, filepath.Join(assetsPrefix, rel))
		}
	}
	return paths
}

// Uninstall removes exactly what install wrote, one path at a time.
func Uninstall(opts *Opts, stdout, stderr io.Writer) int {
	if err := opts.FetchDeps.CheckArch(); err != nil {
		fmt.Fprintf(stderr, "aiboxd uninstall: %v\n", err)
		return ExitFail
	}
	// Resolve ONCE: an unusable record is refused here, and the same value is
	// then validated and used for every removal.
	assetsPrefix := uninstallAssetsPrefix(opts)
	if err := validateUninstallPaths(opts, assetsPrefix); err != nil {
		fmt.Fprintf(stderr, "aiboxd uninstall: %v\n", err)
		return ExitFail
	}
	if opts.DestDir == "" {
		if code := deactivateUnit(opts, stderr); code != ExitOK {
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
	for _, p := range uninstallPathsFor(opts, assetsPrefix) {
		if _, err := removeStagedTarget(opts, root, opts.Under(p), false); err != nil {
			fmt.Fprintf(stderr, "aiboxd uninstall: remove %s: %v\n", opts.Under(p), err)
			failed = true
		}
	}
	if opts.Purge {
		for _, p := range purgePaths(opts) {
			full, err := opts.purgeTarget(p)
			if err != nil {
				fmt.Fprintf(stderr, "aiboxd uninstall: %v\n", err)
				failed = true
				continue
			}
			removed, err := removeStagedTarget(opts, root, full, true)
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
		if code := reloadUnit(opts, stderr); code != ExitOK {
			failed = true
		}
	}
	if failed {
		return ExitFail
	}
	return ExitOK
}
