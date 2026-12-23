package preflight

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"aiboxd/internal/adapters/outbound/host/install/config"
	"aiboxd/internal/adapters/outbound/host/install/options"
)

// preflightAssets refuses a missing, non-regular or unreadable asset and a
// dangling kernel link before any write, so a failed install leaves nothing
// behind.
func PreflightAssets(opts *options.Opts, stderr io.Writer) int {
	failed := false
	for _, rel := range options.PlanAssets(opts) {
		p := filepath.Join(opts.AssetsDir, rel)
		fi, err := os.Lstat(p)
		if err != nil {
			fmt.Fprintf(stderr, "MISSING: %s\n", p)
			failed = true
			continue
		}
		if rel == options.KernelLinkRel {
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
		return options.ExitFail
	}
	return options.ExitOK
}

// PreflightConfig checks config.toml before any write: absent means it will be
// created; an existing path must resolve (no dangling symlink, one hop only) to
// a readable regular file, which an upgrade preserves. It reports the existing
// body, whether a valid config already exists, its mode, and the resolved target
// path when the config is a symlink so the atomic rewrite lands on the target
// and the link survives.
func PreflightConfig(opts *options.Opts, stderr io.Writer) ([]byte, bool, os.FileMode, string, int) {
	full := opts.Under(filepath.Join(opts.ConfigDir, "config.toml"))
	fi, err := options.ResolveFS(opts).Lstat(full)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, 0, "", options.ExitOK
	}
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: stat %s: %v\n", full, err)
		return nil, false, 0, "", options.ExitFail
	}
	resolved := ""
	if fi.Mode()&os.ModeSymlink != 0 {
		target, terr := resolveConfigSymlinkTarget(opts, full)
		if terr != nil {
			fmt.Fprintf(stderr, "aiboxd install: %v\n", terr)
			return nil, false, 0, "", options.ExitFail
		}
		tfi, lerr := os.Lstat(target)
		if lerr != nil {
			fmt.Fprintf(stderr, "aiboxd install: %s is a dangling symlink: %v\n", full, lerr)
			return nil, false, 0, "", options.ExitFail
		}
		if tfi.Mode()&os.ModeSymlink != 0 {
			fmt.Fprintf(stderr, "aiboxd install: %s points at %s, which is itself a symlink; refusing to follow more than one hop\n", full, target)
			return nil, false, 0, "", options.ExitFail
		}
		fi = tfi
		resolved = target
	}
	if !fi.Mode().IsRegular() {
		fmt.Fprintf(stderr, "aiboxd install: %s exists but is not a regular file (mode %v)\n", full, fi.Mode())
		return nil, false, 0, "", options.ExitFail
	}
	f, err := os.Open(full)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %s exists but is not readable: %v\n", full, err)
		return nil, true, 0, "", options.ExitFail
	}
	defer f.Close()
	body, err := io.ReadAll(f)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: read %s: %v\n", full, err)
		return nil, true, 0, "", options.ExitFail
	}
	return body, true, fi.Mode().Perm(), resolved, options.ExitOK
}

// resolveConfigSymlinkTarget resolves one symlink hop at full. A relative
// target resolves against the link's directory; an absolute target names an
// install path, which under DESTDIR maps into the staged tree unless it already
// points inside it. A link to a path outside the install tree is still followed:
// that is what the operator asked for by linking.
func resolveConfigSymlinkTarget(opts *options.Opts, full string) (string, error) {
	link, err := os.Readlink(full)
	if err != nil {
		return "", fmt.Errorf("read symlink %s: %w", full, err)
	}
	target := link
	if filepath.IsAbs(target) {
		if opts.DestDir != "" {
			cleanDest := filepath.Clean(opts.DestDir)
			if target != cleanDest && !strings.HasPrefix(target, cleanDest+string(filepath.Separator)) {
				target = opts.Under(target)
			}
		}
	} else {
		target = filepath.Join(filepath.Dir(full), target)
	}
	return filepath.Clean(target), nil
}

// resolvedAssetsPrefix is the asset root install WOULD choose for these options.
// The default InstalledAssetsDir stays the documented default; when its
// destination is on a read-only filesystem (or otherwise unwritable) it falls
// back to <StateDir>/assets so `aiboxd install` succeeds without extra flags.
// A custom -assets-prefix is never relocated: an unwritable custom target is
// refused in preflightWritable instead.
//
// INSTALL IS THE ONLY CALLER THAT MAY USE THIS CHOICE DIRECTLY. It is a PROBE of
// the current host, and uninstall must not re-run it: /usr's writability can
// change between install and uninstall, and recomputing then targets a tree
// install never wrote. Uninstall goes through uninstallAssetsPrefix, which reads
// the prefix install recorded.
func ResolvedAssetsPrefix(opts *options.Opts) string {
	if opts.AssetsPrefix != options.InstalledAssetsDir {
		return opts.AssetsPrefix
	}
	if err := options.ResolveFS(opts).Writable(opts.Under(options.InstalledAssetsDir)); err == nil {
		return options.InstalledAssetsDir
	}
	return filepath.Join(options.ResolvedStateDir(opts), "assets")
}

// assetsDirFlag is the ExecStart flag that records the installed asset root.
const assetsDirFlag = "-assets-dir="

// assetsPrefixRecord is assetsPrefixRecordAt's answer: the prefix install
// recorded, whether one was found, and why it is unusable when found is false.
type assetsPrefixRecord struct {
	prefix string
	found  bool
	// err is set when a record EXISTS but cannot be trusted (unreadable unit, a
	// path that escapes DESTDIR, an unsafe value). The caller refuses rather than
	// falling back to a probe that would remove from somewhere else.
	err error
}

// unitsRecordingPrefix returns the unit file paths that may carry the record,
// the paths install actually wrote for these options.
func unitsRecordingPrefix(opts *options.Opts) []string {
	return []string{filepath.Join(opts.ResolvedUnitDir(), "aiboxd.service")}
}

// assetsPrefixRecordAt reads the asset prefix an install recorded, from the
// files it wrote: the unit's ExecStart (`-assets-dir=<path>`) first, because
// install always writes it — the generated config may be the operator's and
// name a tree install never touched — and the config's `assets-dir` key second,
// for a deployment that moved the record out of the unit.
//
// A path read from a file is validated exactly like an option: validatePath for
// its shape, and purgeTarget for DESTDIR containment. An unusable record is an
// error, never a quiet fallback: falling back would remove from a tree the
// record contradicts.
func AssetsPrefixRecordAt(opts *options.Opts) assetsPrefixRecord {
	fs := options.ResolveFS(opts)
	var firstErr error
	files := append([]string{}, unitsRecordingPrefix(opts)...)
	files = append(files, filepath.Join(opts.ConfigDir, "config.toml"))
	for _, rel := range files {
		full := opts.Under(rel)
		body, err := fs.Open(full)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("read the install record %s: %w", full, err)
			}
			continue
		}
		text, rerr := io.ReadAll(body)
		fs.CloseFile(body)
		if rerr != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("read the install record %s: %w", full, rerr)
			}
			continue
		}
		path := RecordedPrefixIn(rel, string(text))
		if path == "" {
			continue
		}
		if err := ValidatePath("assets prefix recorded in "+full, path); err != nil {
			return assetsPrefixRecord{err: err}
		}
		return assetsPrefixRecord{prefix: path, found: true}
	}
	if firstErr != nil {
		return assetsPrefixRecord{err: firstErr}
	}
	return assetsPrefixRecord{}
}

// recordedPrefixIn extracts the asset prefix from one recorded file: the
// `-assets-dir=` operand of a unit's ExecStart, or the `assets-dir = "..."` value
// of a config.
func RecordedPrefixIn(name, body string) string {
	if strings.HasSuffix(name, ".service") {
		for _, line := range strings.Split(body, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "ExecStart=") {
				continue
			}
			for _, f := range strings.Fields(line) {
				if v, ok := strings.CutPrefix(f, assetsDirFlag); ok {
					return v
				}
			}
		}
		return ""
	}
	if value, ok := config.TopLevelValue(body, "assets-dir"); ok {
		return value
	}
	return ""
}

// RecordedUnitAssetsPrefix is the asset prefix an earlier install recorded in
// the unit's ExecStart for these options, or "" when there is no unit or no
// record. Install reads it before rewriting the unit so a relocated config is
// matched against what install itself last recorded, never the operator's own
// config value.
func RecordedUnitAssetsPrefix(opts *options.Opts) string {
	fs := options.ResolveFS(opts)
	full := opts.Under(unitsRecordingPrefix(opts)[0])
	f, err := fs.Open(full)
	if err != nil {
		return ""
	}
	text, rerr := io.ReadAll(f)
	fs.CloseFile(f)
	if rerr != nil {
		return ""
	}
	return RecordedPrefixIn("aiboxd.service", string(text))
}

// uninstallAssetsPrefix is the asset root an uninstall removes from: the prefix
// install RECORDED when one is there, and today's resolution only when there is
// none (an install predating the record, or a -destdir staging install that left
// no unit and no config).
//
// An unusable record falls back to the session's -assets-prefix, never to the
// <StateDir>/assets relocation: that relocation is install's write-time choice
// and removing from it on a guess is how the wrong tree gets deleted.
func UninstallAssetsPrefix(opts *options.Opts) string {
	rec := AssetsPrefixRecordAt(opts)
	if rec.err != nil {
		return opts.AssetsPrefix
	}
	if rec.found {
		return rec.prefix
	}
	return ResolvedAssetsPrefix(opts)
}

// preflightWritable refuses an unwritable destination directory before any
// write, so a failed install cannot leave a config or unit naming a tree it
// could not create.
func PreflightWritable(opts *options.Opts, assetsPrefix string, stderr io.Writer) int {
	type dest struct{ kind, path string }
	dirs := []dest{
		{"bin directory", filepath.Join(opts.Prefix, "bin")},
		{"unit directory", opts.ResolvedUnitDir()},
		{"config directory", opts.ConfigDir},
		{"assets directory", assetsPrefix},
	}
	for _, d := range options.RuntimeDirs(opts) {
		dirs = append(dirs, dest{"runtime directory", d})
	}
	fs := options.ResolveFS(opts)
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
		return options.ExitFail
	}
	return options.ExitOK
}
