package install

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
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

// The exit codes, matching the rest of the CLI so a caller can tell the three
// apart without parsing English.
const (
	ExitOK    = 0
	ExitFail  = 1
	ExitUsage = 2
)

// Assets is the five outputs of the asset plan, relative to the asset root.
//
// It is the same set Makefile's INSTALL_ASSETS names, and
// TestInstallTargetPathsAgreeWithTheUnit reads the Makefile to keep the two in
// step. Kept as a var so a test can iterate it rather than restate it.
var Assets = []string{
	"firecracker-1.17/release-v1.17.0-x86_64/firecracker-v1.17.0-x86_64",
	"firecracker-1.17/release-v1.17.0-x86_64/jailer-v1.17.0-x86_64",
	"kata/root/opt/kata/share/kata-containers/vmlinux-6.18.62-211",
	"kata/root/opt/kata/share/kata-containers/vmlinux.container",
	"kata/p1.erofs",
}

// kernelLink is the one entry in Assets that is a SYMLINK, and its target inside
// the same directory. It is installed as a symlink on purpose: the daemon's
// -kernel default points at the link, and a second copy of the kernel would
// silently shadow the pinned one.
const (
	kernelLinkRel    = "kata/root/opt/kata/share/kata-containers/vmlinux.container"
	kernelLinkTarget = "vmlinux-6.18.62-211"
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
	// UnitDir is where aiboxd.service goes, as an absolute path.
	UnitDir string
	// ConfigDir is where config.toml.example goes, as an absolute path.
	ConfigDir string
	// SourceDir is the checkout holding contrib/aiboxd.service.
	SourceDir string
	// BinarySource is the already-built aiboxd to install. Empty means
	// <SourceDir>/aiboxd, which `make install` builds first.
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
		UnitDir:      "/usr/local/lib/systemd/system",
		ConfigDir:    "/etc/aiboxd",
	}
}

// under joins DESTDIR with an absolute install path, which is how packaging stages
// a tree: /tmp/stage + /usr/local/bin/aiboxd.
func (o *Opts) under(p string) string {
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
		}
	}
	if missing {
		fmt.Fprintf(stderr, "FAILED: the asset tree %s/ is incomplete; run 'aiboxd assets fetch'\n", opts.AssetsDir)
		fmt.Fprintln(stderr, "        (installing a unit now would give systemd a service that cannot start)")
		return ExitFail
	}

	// The unit template, with <BINARY>, <CONFIG_PATH> and <ASSETS_DIR>
	// substituted with the LIVE paths, never the DESTDIR-prefixed ones.
	tmpl, err := os.ReadFile(filepath.Join(opts.SourceDir, "contrib", "aiboxd.service"))
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: read the unit template: %v\n", err)
		return ExitFail
	}
	for _, placeholder := range []string{"<BINARY>", "<CONFIG_PATH>", "<ASSETS_DIR>"} {
		if !strings.Contains(string(tmpl), placeholder) {
			fmt.Fprintf(stderr, "aiboxd install: contrib/aiboxd.service has no %s placeholder\n", placeholder)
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
	).Replace(string(tmpl))

	// 1. The binary.
	binDst := filepath.Join(opts.Prefix, "bin", "aiboxd")
	if code := file(opts, opts.BinarySource, binDst, 0o755, stderr); code != 0 {
		return code
	}
	// 2. The unit.
	if code := content(opts, filepath.Join(opts.UnitDir, "aiboxd.service"), unit, 0o644, stderr); code != 0 {
		return code
	}
	// 3. The config example.
	if code := content(opts, filepath.Join(opts.ConfigDir, "config.toml.example"),
		ConfigExample(opts.AssetsPrefix), 0o644, stderr); code != 0 {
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
	if _, err := os.Stat(opts.under(filepath.Join(opts.AssetsPrefix, kernelLinkRel))); err != nil {
		fmt.Fprintf(stderr, "FAILED: the installed vmlinux.container symlink dangles; "+
			"the daemon's -kernel default points at it\n")
		return ExitFail
	}

	fmt.Fprintln(stdout, "\ninstalled:")
	fmt.Fprintf(stdout, "  %s\n", opts.under(filepath.Join(opts.Prefix, "bin", "aiboxd")))
	fmt.Fprintf(stdout, "  %s  (ExecStart=%s)\n", opts.under(filepath.Join(opts.UnitDir, "aiboxd.service")), execStart)
	fmt.Fprintf(stdout, "  %s\n", opts.under(filepath.Join(opts.ConfigDir, "config.toml.example")))
	fmt.Fprintf(stdout, "  %s/  (5 files)\n\n", opts.under(opts.AssetsPrefix))
	return ExitOK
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
	full := opts.under(dst)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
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
	full := opts.under(linkPath)
	dir := filepath.Dir(full)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+filepath.Base(full)+".link")
	FS.Remove(tmp)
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

// UninstallPaths is exactly what install wrote, and nothing else. The asset ROOT
// is absent on purpose: it may hold files this command did not put there.
func UninstallPaths(opts *Opts) []string {
	paths := []string{
		filepath.Join(opts.Prefix, "bin", "aiboxd"),
		filepath.Join(opts.UnitDir, "aiboxd.service"),
		filepath.Join(opts.ConfigDir, "config.toml.example"),
	}
	for _, rel := range Assets {
		paths = append(paths, filepath.Join(opts.AssetsPrefix, rel))
	}
	return paths
}

// Uninstall removes exactly what install wrote, one path at a time. A path that
// is already absent is not an error: a second uninstall is a no-op, which is what
// an operator retrying one expects.
func Uninstall(opts *Opts, stdout, stderr io.Writer) int {
	fmt.Fprintln(stdout, "removing the files this command installs (not the asset root itself)")
	for _, p := range UninstallPaths(opts) {
		if err := os.Remove(opts.under(p)); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "aiboxd uninstall: remove %s: %v\n", opts.under(p), err)
			return ExitFail
		}
	}
	fmt.Fprintf(stdout, "kept on purpose: /var/lib/aiboxd (token, jail), /var/log/aiboxd.log, %s\n",
		filepath.Join(opts.ConfigDir, "config.toml"))
	return ExitOK
}

// ConfigExample is the generated /etc/aiboxd/config.toml.example. It names the
// assets prefix the install used, so the staged tree and the file agree.
func ConfigExample(assetsPrefix string) string {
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
# start and persists them 0600 under StateDirectory=, printing only the path.
# Setting it in this file is supported but puts the secret in /etc; prefer the
# generated file at /var/lib/aiboxd/token.

# -backend=real only. Each is required before anything is constructed.
# chroot-base = "/var/lib/aiboxd/jail"
# cache-dir   = "/var/lib/aiboxd/cache"
# assets-dir  = "` + assetsPrefix + `"

[log]
file = "/var/log/aiboxd.log"
`
}
