package install

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"aiboxd/contrib"
	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// This file is `aiboxd install` and `aiboxd uninstall`: what `make install` used
// to do in shell.
//
// WHY IT IS IN THE BINARY. The target built the daemon, substituted an absolute
// path into the unit's <BINARY> placeholder, generated a config example, copied
// exactly five assets and re-created one symlink. Every step is a promise about
// the tree a deployment runs, and a promise expressed in `node -e` and `install(1)`
// is one an operator without node cannot keep. The binary keeps it now.
//
// THE TWO RULES THIS FILE DOES NOT BREAK:
//
//  1. NOTHING IS WRITTEN BEFORE THE ASSETS ARE CHECKED. A unit installed beside no
//     assets is a service systemd restarts forever, so the preflight runs first and
//     a missing asset is a failure with no partial tree behind it.
//  2. UNINSTALL REMOVES EXACTLY WHAT INSTALL WROTE. It never removes the asset ROOT:
//     `rm -rf /usr/share/aiboxd/assets` would delete an operator's own tree at a
//     path this command merely shares.
//
// DESTDIR/«prefix» IS THE PACKAGING SHAPE the Makefile already had: an empty
// DESTDIR installs into the live system, and a staged one lets a test prove the
// whole tree under t.TempDir() without touching a single system path.

// The exit codes, matching the rest of the CLI so a caller can tell success
// from failure without parsing English.
const (
	ExitOK   = 0
	ExitFail = 1
)

// Assets is the five outputs of the asset plan, relative to the asset root.
//
// It is the same set Makefile's INSTALL_ASSETS names, and
// TestInstallTargetPathsAgreeWithTheUnit reads the Makefile to keep the two in
// step. Kept as a var so a test can iterate it rather than restate it.
var Assets = planAssets()

func planAssets() []string {
	plan := fetch.Plan("")
	out := make([]string, 0, len(plan))
	for _, a := range plan {
		out = append(out, filepath.ToSlash(a.Path))
	}
	return out
}

// kernelLink is the one entry in Assets that is a SYMLINK, and its target inside
// the same directory. It is installed as a symlink on purpose: the daemon's
// -kernel default points at the link, and a second copy of the kernel would
// silently shadow the pinned one.
const (
	kernelLinkRel    = "kata/root/" + fetch.KataMembersDir + fetch.KataKernelLink
	kernelLinkTarget = fetch.KataKernelName
)

// InstalledAssetsDir is the default asset prefix: where an install puts the five
// assets, and what `aiboxd install`'s own default layout names.
const InstalledAssetsDir = "/usr/share/aiboxd/assets"

// Opts is every path an install writes under. The defaults are the Makefile's; a
// test overrides DestDir and the two source paths.
type Opts struct {
	// Prefix is the installation prefix, with no DESTDIR in front of it. The
	// unit's ExecStart is written with THIS, not with DestDir: a staged install
	// must still describe the live system it will be activated on.
	Prefix string
	// DestDir is prepended to every written path. Empty means the live system.
	DestDir string
	// AssetsPrefix is where the five assets go, as an absolute path.
	AssetsPrefix string
	// AssetsDir is the tree the five assets are copied FROM.
	AssetsDir string
	// UnitDir is where aiboxd.service goes, as an absolute path. Empty derives
	// <Prefix>/lib/systemd/system, matching the Makefile's UNITDIR default.
	UnitDir string
	// ConfigDir is where config.toml and config.toml.example go, as an absolute
	// path.
	ConfigDir string
	// BinarySource is the already-built aiboxd to install. Empty means the
	// running executable (the command surface fills this in).
	BinarySource string
}

// DefaultOpts is the Makefile's default layout, so `aiboxd install` with no flags
// stages the same tree `make install` does.
func DefaultOpts() *Opts {
	return &Opts{
		Prefix:       "/usr/local",
		DestDir:      "",
		AssetsPrefix: InstalledAssetsDir,
		AssetsDir:    "assets",
		UnitDir:      "",
		ConfigDir:    "/etc/aiboxd",
	}
}

// ResolvedUnitDir is UnitDir when set, otherwise <Prefix>/lib/systemd/system.
// Deriving it from Prefix is what makes a -prefix install put the unit under
// the same prefix as the binary.
func (o *Opts) ResolvedUnitDir() string {
	if o.UnitDir != "" {
		return o.UnitDir
	}
	return filepath.Join(o.Prefix, "lib", "systemd", "system")
}

// Under joins DESTDIR with an absolute install path, which is how packaging stages
// a tree: /tmp/stage + /usr/local/bin/aiboxd.
func (o *Opts) Under(p string) string {
	return filepath.Join(o.DestDir, p)
}

// Run is the body of an install, separate from flag parsing so a test drives it
// with a DESTDIR it owns and no privilege check.
func Run(opts *Opts, stdout, stderr io.Writer) int {
	// THE PREFLIGHT, before a single write. Both an absent asset and a dangling
	// kernel link are refused here, so a failed install leaves nothing behind.
	missing := false
	for _, rel := range Assets {
		p := filepath.Join(opts.AssetsDir, rel)
		if _, err := os.Lstat(p); err != nil {
			fmt.Fprintf(stderr, "MISSING: %s\n", p)
			missing = true
			continue
		}
		if rel == kernelLinkRel {
			if _, err := os.Stat(p); err != nil {
				fmt.Fprintf(stderr, "MISSING: %s (dangling kernel symlink: %v)\n", p, err)
				missing = true
			}
		}
	}
	if missing {
		fmt.Fprintf(stderr, "FAILED: the asset tree %s/ is incomplete; run 'aiboxd assets fetch'\n", opts.AssetsDir)
		fmt.Fprintln(stderr, "        (installing a unit now would give systemd a service that cannot start)")
		return ExitFail
	}

	// The unit template is embedded in the binary, so an installed binary needs
	// no checkout beside it. <BINARY>, <CONFIG_PATH> and <ASSETS_DIR> are
	// substituted with the LIVE paths, never the DESTDIR-prefixed ones.
	tmpl := contrib.ServiceUnit
	for _, placeholder := range []string{"<BINARY>", "<CONFIG_PATH>", "<ASSETS_DIR>"} {
		if !strings.Contains(tmpl, placeholder) {
			fmt.Fprintf(stderr, "aiboxd install: embedded aiboxd.service has no %s placeholder\n", placeholder)
			return ExitFail
		}
	}
	execStart := filepath.Join(opts.Prefix, "bin", "aiboxd")
	// The config path and the asset root are DERIVED from the install options, so
	// a --configdir or --assets-prefix install writes a unit that points at what
	// it actually installed. A hardcoded /etc/aiboxd here is the drift this
	// substitution exists to prevent: the assets would land in one tree and the
	// unit would name another.
	//
	// The binary placeholder is the WHOLE binary path, not a prefix the template
	// appends "/aiboxd" to. The template used to write "<BINARY>/aiboxd" and
	// substitute the prefix, which silently produced ".../bin/aiboxd/aiboxd" for
	// any prefix other than the default. One placeholder, one meaning.
	configPath := filepath.Join(opts.ConfigDir, "config.toml")
	unit := strings.NewReplacer(
		"<BINARY>", execStart,
		"<CONFIG_PATH>", configPath,
		"<ASSETS_DIR>", opts.AssetsPrefix,
	).Replace(tmpl)

	// 1. The binary.
	binDst := filepath.Join(opts.Prefix, "bin", "aiboxd")
	if code := file(opts, opts.BinarySource, binDst, 0o755, stderr); code != 0 {
		return code
	}
	// 2. The unit.
	unitDir := opts.ResolvedUnitDir()
	if code := content(opts, filepath.Join(unitDir, "aiboxd.service"), unit, 0o644, stderr); code != 0 {
		return code
	}
	// 3. The config example, and the real config when absent.
	configBody := ConfigExample(opts.AssetsPrefix)
	if code := content(opts, filepath.Join(opts.ConfigDir, "config.toml.example"), configBody, 0o644, stderr); code != 0 {
		return code
	}
	if code := configIfAbsent(opts, filepath.Join(opts.ConfigDir, "config.toml"), configBody, stderr); code != 0 {
		return code
	}
	// 4. The five assets, the kernel link last and as a LINK.
	for _, rel := range Assets {
		src := filepath.Join(opts.AssetsDir, rel)
		dst := filepath.Join(opts.AssetsPrefix, rel)
		if rel == kernelLinkRel {
			if err := Symlink(opts, dst, kernelLinkTarget); err != nil {
				fmt.Fprintf(stderr, "aiboxd install: link %s: %v\n", dst, err)
				return ExitFail
			}
			continue
		}
		if code := file(opts, src, dst, 0o755, stderr); code != 0 {
			return code
		}
	}

	// The link has to resolve, or the daemon's -kernel default points at nothing.
	if _, err := os.Stat(opts.Under(filepath.Join(opts.AssetsPrefix, kernelLinkRel))); err != nil {
		fmt.Fprintf(stderr, "FAILED: the installed vmlinux.container symlink dangles; "+
			"the daemon's -kernel default points at it\n")
		return ExitFail
	}

	fmt.Fprintln(stdout, "\ninstalled:")
	fmt.Fprintf(stdout, "  %s\n", opts.Under(filepath.Join(opts.Prefix, "bin", "aiboxd")))
	fmt.Fprintf(stdout, "  %s  (ExecStart=%s)\n", opts.Under(filepath.Join(unitDir, "aiboxd.service")), execStart)
	fmt.Fprintf(stdout, "  %s\n", opts.Under(filepath.Join(opts.ConfigDir, "config.toml.example")))
	fmt.Fprintf(stdout, "  %s\n", opts.Under(filepath.Join(opts.ConfigDir, "config.toml")))
	fmt.Fprintf(stdout, "  %s/  (5 files)\n\n", opts.Under(opts.AssetsPrefix))
	return ExitOK
}

// configIfAbsent writes the real config.toml only when the path does not exist:
// a first install leaves a runnable file the unit's -config names, while an
// upgrade never overwrites the operator's settings.
func configIfAbsent(opts *Opts, dst, body string, stderr io.Writer) int {
	full := opts.Under(dst)
	if _, err := lstat(full); err == nil {
		return ExitOK
	} else if !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "aiboxd install: stat %s: %v\n", full, err)
		return ExitFail
	}
	return Content(opts, dst, body, 0o644, stderr)
}

// file copies src to dst with mode, creating parents and replacing an existing
// destination atomically.
func file(opts *Opts, src, dst string, mode os.FileMode, stderr io.Writer) int {
	body, err := os.ReadFile(src)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: read %s: %v\n", src, err)
		return ExitFail
	}
	return content(opts, dst, string(body), mode, stderr)
}

// Content writes body to dst atomically: a temp file in the destination
// directory, fsync'd and renamed, so an interrupted install cannot leave a
// half-written file a service would try to execute. The destination directory is
// fsync'd after the rename, so the new NAME is durable too and not only the file
// it points at.
//
// It is exported so the durability tests can drive it directly with a seam that
// fails at a chosen step.
func Content(opts *Opts, dst, body string, mode os.FileMode, stderr io.Writer) int {
	full := opts.Under(dst)
	if err := mkdirAll(filepath.Dir(full), 0o755); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: mkdir %s: %v\n", filepath.Dir(full), err)
		return ExitFail
	}
	tmp, err := FS.CreateTemp(filepath.Dir(full), ".aiboxd-install-*")
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: temp file: %v\n", err)
		return ExitFail
	}
	defer FS.Remove(tmp.Name())

	if _, err := tmp.WriteString(body); err != nil {
		FS.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: write %s: %v\n", full, err)
		return ExitFail
	}
	if err := tmp.Chmod(mode); err != nil {
		FS.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: chmod %s: %v\n", full, err)
		return ExitFail
	}
	if err := FS.SyncFile(tmp); err != nil {
		FS.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: fsync %s: %v\n", full, err)
		return ExitFail
	}
	if err := FS.CloseFile(tmp); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: close %s: %v\n", full, err)
		return ExitFail
	}
	if err := FS.Rename(tmp.Name(), full); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: rename into %s: %v\n", full, err)
		return ExitFail
	}
	if err := FS.SyncDir(filepath.Dir(full)); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: fsync %s: %v\n", filepath.Dir(full), err)
		return ExitFail
	}
	return ExitOK
}

// Symlink writes linkPath as a symlink to target, replacing whatever was there.
// -f semantics: a second install overwrites rather than failing.
//
// THE REPLACEMENT IS ATOMIC: a temp link in the same directory is created and
// renamed over the destination, so there is no window in which the path does not
// exist (the previous unlink-then-symlink pair had one, and a reader during it saw
// ENOENT rather than the old or the new link). The directory is fsync'd after the
// rename for the same reason Content's is.
func Symlink(opts *Opts, linkPath, target string) error {
	full := opts.Under(linkPath)
	dir := filepath.Dir(full)
	if err := mkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := FS.CreateTemp(dir, "."+filepath.Base(full)+".link-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err := FS.CloseFile(f); err != nil {
		FS.Remove(tmp)
		return err
	}
	if err := FS.Remove(tmp); err != nil {
		return err
	}
	if err := FS.Symlink(target, tmp); err != nil {
		return err
	}
	if err := FS.Rename(tmp, full); err != nil {
		FS.Remove(tmp)
		return err
	}
	return FS.SyncDir(dir)
}

// content is Content under the package's own name.
func content(opts *Opts, dst, body string, mode os.FileMode, stderr io.Writer) int {
	return Content(opts, dst, body, mode, stderr)
}
