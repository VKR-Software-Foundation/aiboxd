package install

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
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
func preflightConfig(opts *Opts, stderr io.Writer) ([]byte, bool, os.FileMode, int) {
	full := opts.Under(filepath.Join(opts.ConfigDir, "config.toml"))
	fi, err := opts.fs().Lstat(full)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, 0, ExitOK
	}
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: stat %s: %v\n", full, err)
		return nil, false, 0, ExitFail
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		target, serr := os.Stat(full)
		if serr != nil {
			fmt.Fprintf(stderr, "aiboxd install: %s is a dangling symlink: %v\n", full, serr)
			return nil, false, 0, ExitFail
		}
		fi = target
	}
	if !fi.Mode().IsRegular() {
		fmt.Fprintf(stderr, "aiboxd install: %s exists but is not a regular file (mode %v)\n", full, fi.Mode())
		return nil, false, 0, ExitFail
	}
	f, err := os.Open(full)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %s exists but is not readable: %v\n", full, err)
		return nil, true, 0, ExitFail
	}
	defer f.Close()
	body, err := io.ReadAll(f)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: read %s: %v\n", full, err)
		return nil, true, 0, ExitFail
	}
	return body, true, fi.Mode().Perm(), ExitOK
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
func resolvedAssetsPrefix(opts *Opts) string {
	if opts.AssetsPrefix != InstalledAssetsDir {
		return opts.AssetsPrefix
	}
	if err := opts.fs().Writable(opts.Under(InstalledAssetsDir)); err == nil {
		return InstalledAssetsDir
	}
	return filepath.Join(resolvedStateDir(opts), "assets")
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
func unitsRecordingPrefix(opts *Opts) []string {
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
func assetsPrefixRecordAt(opts *Opts) assetsPrefixRecord {
	fs := opts.fs()
	var firstErr error
	for _, rel := range append(unitsRecordingPrefix(opts), filepath.Join(opts.ConfigDir, "config.toml")) {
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
		path := recordedPrefixIn(rel, string(text))
		if path == "" {
			continue
		}
		if err := validatePath("assets prefix recorded in "+full, path); err != nil {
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
func recordedPrefixIn(name, body string) string {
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
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		eq := strings.Index(trimmed, "=")
		if eq < 0 || strings.TrimSpace(trimmed[:eq]) != "assets-dir" {
			continue
		}
		value := strings.TrimSpace(trimmed[eq+1:])
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			return value[1 : len(value)-1]
		}
		return value
	}
	return ""
}

// uninstallAssetsPrefix is the asset root an uninstall removes from: the prefix
// install RECORDED when one is there, and today's resolution only when there is
// none (an install predating the record, or a -destdir staging install that left
// no unit and no config).
//
// An unusable record falls back to the session's -assets-prefix, never to the
// <StateDir>/assets relocation: that relocation is install's write-time choice
// and removing from it on a guess is how the wrong tree gets deleted.
func uninstallAssetsPrefix(opts *Opts) string {
	rec := assetsPrefixRecordAt(opts)
	if rec.err != nil {
		return opts.AssetsPrefix
	}
	if rec.found {
		return rec.prefix
	}
	return resolvedAssetsPrefix(opts)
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
