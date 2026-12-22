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
var Assets = planAssetsFor(&Opts{})

func planAssetsFor(opts *Opts) []string {
	plan := opts.FetchDeps.Plan("")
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

// defaultStateDir and defaultLogFile are the daemon's default state directory
// and log file, and what uninstall -purge removes when no override is given.
const (
	defaultStateDir = "/var/lib/aiboxd"
	defaultLogFile  = "/var/log/aiboxd.log"
)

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
	// StateDir is the daemon's state directory (token, jail, cache), as an
	// absolute path. Uninstall -purge removes it.
	StateDir string
	// LogFile is the daemon's log file, as an absolute path. Uninstall -purge
	// removes it.
	LogFile string
	// BinarySource is the already-built aiboxd to install. Empty means the
	// running executable (the command surface fills this in).
	BinarySource string
	// Purge makes uninstall also remove config.toml, the daemon state tree and
	// its log file. False keeps them, which is the default uninstall contract.
	Purge     bool
	FetchDeps fetch.Deps                          // fetch deps for the arch check; zero is production
	FS        *FSOps                              // filesystem seam; nil means real os operations
	SameFile  func(os.FileInfo, os.FileInfo) bool // directory identity check; nil means os.SameFile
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
		StateDir:     defaultStateDir,
		LogFile:      defaultLogFile,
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

// resolvedStateDir is StateDir when set, otherwise the daemon's default. A
// literal Opts with an empty field still resolves the default path.
func resolvedStateDir(opts *Opts) string {
	if opts.StateDir != "" {
		return opts.StateDir
	}
	return defaultStateDir
}

// resolvedLogFile is LogFile when set, otherwise the daemon's default.
func resolvedLogFile(opts *Opts) string {
	if opts.LogFile != "" {
		return opts.LogFile
	}
	return defaultLogFile
}

// Run is the body of an install, separate from flag parsing so a test drives it
// with a DESTDIR it owns and no privilege check.
func Run(opts *Opts, stdout, stderr io.Writer) int {
	// The architecture check runs BEFORE the preflight: on an unsupported arch
	// fetch.Plan is empty, so an existence-only loop would pass vacuously and
	// write a partial tree. Refuse with the host and supported arch named.
	if err := opts.FetchDeps.CheckArch(); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %v\n", err)
		return ExitFail
	}

	if err := validateOptsPaths(opts); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %v\n", err)
		return ExitFail
	}

	// THE PREFLIGHT, before a single write. An absent, non-regular or unreadable
	// asset, a dangling kernel link, and a dangling config.toml symlink are all
	// refused here, so a failed install leaves nothing behind.
	if code := preflightAssets(opts, stderr); code != ExitOK {
		return code
	}
	configExists, code := preflightConfig(opts, stderr)
	if code != ExitOK {
		return code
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
	configBody := configExampleWithPaths(opts.AssetsPrefix, resolvedStateDir(opts), resolvedLogFile(opts))
	if code := content(opts, filepath.Join(opts.ConfigDir, "config.toml.example"), configBody, 0o644, stderr); code != 0 {
		return code
	}
	configWritten := false
	if !configExists {
		if code := content(opts, configPath, configBody, 0o644, stderr); code != 0 {
			return code
		}
		configWritten = true
	}
	// 4. The five assets, the kernel link last and as a LINK.
	for _, rel := range planAssetsFor(opts) {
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
	if configWritten || configExists {
		fmt.Fprintf(stdout, "  %s\n", opts.Under(configPath))
	}
	fmt.Fprintf(stdout, "  %s/  (5 files)\n\n", opts.Under(opts.AssetsPrefix))
	return ExitOK
}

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
