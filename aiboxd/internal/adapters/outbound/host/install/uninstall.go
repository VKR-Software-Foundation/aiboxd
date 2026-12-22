package install

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// validateOptsPaths refuses unsafe layout paths and symlinked DESTDIR components.
func validateOptsPaths(opts *Opts) error {
	for _, p := range []struct{ kind, path string }{
		{"prefix", opts.Prefix}, {"unit directory", opts.ResolvedUnitDir()},
		{"config directory", opts.ConfigDir}, {"assets prefix", opts.AssetsPrefix},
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
	paths := UninstallPaths(opts)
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

// UninstallPaths is what install wrote (the asset ROOT is excluded); Uninstall checks CheckArch.
func UninstallPaths(opts *Opts) []string {
	paths := []string{
		filepath.Join(opts.Prefix, "bin", "aiboxd"),
		filepath.Join(opts.ResolvedUnitDir(), "aiboxd.service"),
		filepath.Join(opts.ConfigDir, "config.toml.example"),
	}
	for _, rel := range Assets {
		paths = append(paths, filepath.Join(opts.AssetsPrefix, rel))
	}
	return paths
}

// Uninstall removes exactly what install wrote, one path at a time.
func Uninstall(opts *Opts, stdout, stderr io.Writer) int {
	if err := fetch.CheckArch(); err != nil {
		fmt.Fprintf(stderr, "aiboxd uninstall: %v\n", err)
		return ExitFail
	}
	if err := validateOptsPaths(opts); err != nil {
		fmt.Fprintf(stderr, "aiboxd uninstall: %v\n", err)
		return ExitFail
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
	fmt.Fprintln(stdout, "removing the files this command installs (not the asset root itself)")
	for _, p := range UninstallPaths(opts) {
		if _, err := removeStagedTarget(opts, root, opts.Under(p), false); err != nil {
			fmt.Fprintf(stderr, "aiboxd uninstall: remove %s: %v\n", opts.Under(p), err)
			return ExitFail
		}
	}
	if opts.Purge {
		for _, p := range purgePaths(opts) {
			full, err := opts.purgeTarget(p)
			if err != nil {
				fmt.Fprintf(stderr, "aiboxd uninstall: %v\n", err)
				return ExitFail
			}
			removed, err := removeStagedTarget(opts, root, full, true)
			if err != nil {
				fmt.Fprintf(stderr, "aiboxd uninstall: purge %s: %v\n", full, err)
				return ExitFail
			}
			if removed {
				fmt.Fprintf(stdout, "purged: %s\n", full)
			} else {
				fmt.Fprintf(stdout, "already absent: %s\n", full)
			}
		}
		return ExitOK
	}
	fmt.Fprintf(stdout, "kept on purpose: the daemon's state directory (token, jail), its log file, and %s\n",
		filepath.Join(opts.ConfigDir, "config.toml"))
	return ExitOK
}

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
		return removeTree(full)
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
	return removeInRoot(root, rel)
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
func removeTree(path string) (bool, error) {
	parent, err := os.OpenRoot(filepath.Dir(path))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer parent.Close()
	return removeInRoot(parent, filepath.Base(path))
}

// sameFile is the identity check removeInRoot uses against directory swaps.
var sameFile = os.SameFile

// testSetSameFile installs a comparator for a test and returns a restore closure.
func testSetSameFile(fn func(os.FileInfo, os.FileInfo) bool) func() {
	prev := sameFile
	sameFile = fn
	return func() { sameFile = prev }
}

// removeInRoot removes name relative to root, refusing a directory swapped to a link.
func removeInRoot(root *os.Root, name string) (bool, error) {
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
	if !sameFile(fi, opened) {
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
		if _, err := removeInRoot(sub, e.Name()); err != nil {
			return false, err
		}
	}
	if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return true, nil
}

// ConfigExample is the generated /etc/aiboxd/config.toml.example.
func ConfigExample(assetsPrefix string) string {
	return configExampleWithPaths(assetsPrefix, defaultStateDir, defaultLogFile)
}

// configExampleWithPaths generates the example naming the given state and log paths.
func configExampleWithPaths(assetsPrefix, stateDir, logFile string) string {
	stateDir = filepath.Clean(stateDir)
	logFile = filepath.Clean(logFile)
	stateKeys := `# -backend=real only. Each is required before anything is constructed.
# token-file  = "` + stateDir + `/token"
# chroot-base = "` + stateDir + `/jail"
# cache-dir   = "` + stateDir + `/cache"
# assets-dir  = "` + assetsPrefix + `"`
	if stateDir != defaultStateDir {
		stateKeys = `# Active because -state-dir named a custom directory, so the daemon uses
# the same state paths that uninstall -purge removes.
token-file = "` + stateDir + `/token"
chroot-base = "` + stateDir + `/jail"
cache-dir = "` + stateDir + `/cache"

# -backend=real only. Each is required before anything is constructed.
# assets-dir  = "` + assetsPrefix + `"`
	}
	return `# aiboxd configuration. Installed by ` + "`aiboxd install`" + `; see ` + "`aiboxd help`" + ` and
# ` + "`aiboxd run -h`" + ` for every key. Precedence: flag > environment > this file >
# default.
#
# backend = "fake" runs with no Firecracker, no root and no network — the way to
# prove this unit and this file before switching to "real".
backend = "fake"

# The Vercel-compatible API. Empty runs the built-in demo instead of serving.
http = "127.0.0.1:8081"

# How many sandboxes this daemon will hold at once. 0 (the default) is uncapped.
# At the limit a create is refused with HTTP 503 sandbox_capacity_exhausted BEFORE
# anything is provisioned. Note the client retries 5xx, so a refused create is
# seen as up to three POSTs.
# max-sandboxes = 8

# The jailer's no-file limit. 0 derives min(the daemon's hard RLIMIT_NOFILE, the
# ceiling below); raise the ceiling only if the VMM needs more descriptors than
# that, and prefer raising the daemon's hard limit (LimitNOFILE= in the unit).
# vmm-no-file = 0
# vmm-no-file-ceiling = 1048576

# The guest's resolver list. Left unset, it is derived from /etc/resolv.conf
# with every 127.0.0.0/8 entry skipped.
# dns = ["192.0.2.53"]

# auth-token is NOT set here on purpose: run generates 32 random bytes on first
# start and persists them 0600 at the token file, printing only the path.
# Setting it in this file is supported but puts the secret in /etc; prefer the
# generated file at ` + stateDir + `/token (moved with token-file).

` + stateKeys + `

[log]
file = "` + logFile + `"
`
}
