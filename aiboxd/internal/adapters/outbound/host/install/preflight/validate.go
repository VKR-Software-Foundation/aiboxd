package preflight

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"aiboxd/internal/adapters/outbound/host/install/options"
)

// validateOptsPaths refuses unsafe layout paths and symlinked DESTDIR components.
func ValidateOptsPaths(opts *options.Opts) error {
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
func ValidateUninstallPaths(opts *options.Opts, assetsPrefix string) error {
	if rec := AssetsPrefixRecordAt(opts); rec.err != nil {
		return rec.err
	}
	return validateLayoutPaths(opts, assetsPrefix)
}

// validateLayoutPaths refuses each layout path, and under DESTDIR refuses one
// that escapes it or has a symlinked parent component.
func validateLayoutPaths(opts *options.Opts, assetsPrefix string) error {
	for _, p := range []struct{ kind, path string }{
		{"prefix", opts.Prefix}, {"unit directory", opts.ResolvedUnitDir()},
		{"config directory", opts.ConfigDir}, {"assets prefix", assetsPrefix},
		{"state directory", options.ResolvedStateDir(opts)}, {"log file", options.ResolvedLogFile(opts)},
	} {
		if opts.DestDir != "" {
			if _, err := options.PurgeTarget(opts, p.path); err != nil {
				return err
			}
		}
		if err := ValidatePath(p.kind, p.path); err != nil {
			return err
		}
	}
	if opts.DestDir == "" {
		return nil
	}
	paths := options.UninstallPathsFor(opts, assetsPrefix)
	if opts.Purge {
		paths = append(paths, options.PurgePaths(opts)...)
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
		} else if err := options.RejectSymlinkComponents(root, rel); err != nil {
			return err
		}
	}
	return nil
}

// validatePath requires an absolute, clean, non-root, TOML-safe path with no "..".
func ValidatePath(kind, p string) error {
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
