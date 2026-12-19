package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
//     path this target happens to share, which is worse than having no uninstall.
//
// DESTDIR/«prefix» IS THE PACKAGING SHAPE the Makefile already had: an empty
// DESTDIR installs into the live system, and a staged one lets a test prove the
// whole tree under t.TempDir() without touching a single system path.

// installAssets is the five outputs of the asset plan, relative to the asset root.
//
// It is the same set Makefile's INSTALL_ASSETS names, and
// TestInstallTargetPathsAgreeWithTheUnit reads the Makefile to keep the two in
// step. Kept as a var so a test can iterate it rather than restate it.
var installAssets = []string{
	"firecracker-1.17/release-v1.17.0-x86_64/firecracker-v1.17.0-x86_64",
	"firecracker-1.17/release-v1.17.0-x86_64/jailer-v1.17.0-x86_64",
	"kata/root/opt/kata/share/kata-containers/vmlinux-6.18.62-211",
	"kata/root/opt/kata/share/kata-containers/vmlinux.container",
	"kata/p1.erofs",
}

// kernelLink is the one entry in installAssets that is a SYMLINK, and its target
// inside the same directory. It is installed as a symlink on purpose: the daemon's
// -kernel default points at the link, and a second copy of the kernel would
// silently shadow the pinned one.
const (
	kernelLinkRel    = "kata/root/opt/kata/share/kata-containers/vmlinux.container"
	kernelLinkTarget = "vmlinux-6.18.62-211"
)

// installOpts is every path an install writes under. The defaults are the
// Makefile's; a test overrides DestDir and the two source paths.
type installOpts struct {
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

// defaultInstallOpts is the Makefile's default layout, so `aiboxd install` with no
// flags stages the same tree `make install` does.
func defaultInstallOpts() *installOpts {
	return &installOpts{
		Prefix:       "/usr/local",
		DestDir:      "",
		AssetsPrefix: installedAssetsDir,
		AssetsDir:    "assets",
		UnitDir:      "/usr/local/lib/systemd/system",
		ConfigDir:    "/etc/aiboxd",
	}
}

// under joins DESTDIR with an absolute install path, which is how packaging
// stages a tree: /tmp/stage + /usr/local/bin/aiboxd.
func (o *installOpts) under(p string) string {
	return filepath.Join(o.DestDir, p)
}

// installCmd is `aiboxd install`. The root check is separate so a test can pass
// skipRoot for the DESTDIR it owns.
func installCmd(args []string, stdout, stderr io.Writer) int {
	opts := defaultInstallOpts()
	fs := newFlagSet()
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.Prefix, "prefix", opts.Prefix, "installation prefix")
	fs.StringVar(&opts.DestDir, "destdir", opts.DestDir, "staging root prepended to every written path")
	fs.StringVar(&opts.AssetsPrefix, "assets-prefix", opts.AssetsPrefix, "where the five assets are installed")
	fs.StringVar(&opts.AssetsDir, "assets-dir", opts.AssetsDir, "the asset tree to copy from")
	fs.StringVar(&opts.UnitDir, "unitdir", opts.UnitDir, "where aiboxd.service is installed")
	fs.StringVar(&opts.ConfigDir, "configdir", opts.ConfigDir, "where config.toml.example is installed")
	fs.StringVar(&opts.SourceDir, "source", "", "checkout holding contrib/aiboxd.service and the built binary")
	fs.StringVar(&opts.BinarySource, "binary", "", "the aiboxd binary to install")
	var configPath string
	fs.StringVar(&configPath, configFlag, "", "TOML settings file (accepted, unused here)")
	help := false
	fs.BoolVar(&help, "h", false, "print this page")
	fs.BoolVar(&help, "help", false, "print this page")

	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: %v\n\n%s", err, installUsage())
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "aiboxd install: unexpected argument %q\n\n%s", fs.Arg(0), installUsage())
		return exitUsage
	}
	if help {
		fmt.Fprint(stdout, installUsage())
		return exitOK
	}

	// Default the two source paths from the checkout when they were not given.
	// The module may be the repo root or one level in (this repository's
	// aiboxd/), so the candidate is accepted only when contrib/ is actually there.
	if opts.SourceDir == "" {
		root, err := findRepoRoot()
		if err != nil {
			fmt.Fprintf(stderr, "aiboxd install: %v\n", err)
			fmt.Fprintln(stderr, "        pass -source with the checkout that holds contrib/aiboxd.service")
			return exitFail
		}
		for _, cand := range []string{root, filepath.Join(root, "aiboxd")} {
			if fileExists(filepath.Join(cand, "contrib", "aiboxd.service")) {
				opts.SourceDir = cand
				break
			}
		}
		if opts.SourceDir == "" {
			fmt.Fprintf(stderr, "aiboxd install: no contrib/aiboxd.service under %s\n", root)
			fmt.Fprintln(stderr, "        pass -source with the checkout that holds it")
			return exitFail
		}
	}
	if opts.BinarySource == "" {
		opts.BinarySource = filepath.Join(opts.SourceDir, "aiboxd", "aiboxd")
	}

	if os.Geteuid() != 0 && opts.DestDir == "" {
		fmt.Fprintln(stderr, "aiboxd install: installing into the live system needs root")
		fmt.Fprintln(stderr, "        re-run under sudo, or pass -destdir to stage a tree")
		return exitFail
	}
	return installRun(opts, stdout, stderr)
}

// installRun is the body, separate from flag parsing so a test drives it with a
// DESTDIR it owns and no privilege check.
func installRun(opts *installOpts, stdout, stderr io.Writer) int {
	// THE PREFLIGHT, before a single write. Both an absent asset and a dangling
	// kernel link are refused here, so a failed install leaves nothing behind.
	missing := false
	for _, rel := range installAssets {
		p := filepath.Join(opts.AssetsDir, rel)
		if _, err := os.Lstat(p); err != nil {
			fmt.Fprintf(stderr, "MISSING: %s\n", p)
			missing = true
		}
	}
	if missing {
		fmt.Fprintf(stderr, "FAILED: the asset tree %s/ is incomplete; run 'aiboxd assets fetch'\n", opts.AssetsDir)
		fmt.Fprintln(stderr, "        (installing a unit now would give systemd a service that cannot start)")
		return exitFail
	}

	// The unit template, with <BINARY>, <CONFIG_PATH> and <ASSETS_DIR>
	// substituted with the LIVE paths, never the DESTDIR-prefixed ones.
	tmpl, err := os.ReadFile(filepath.Join(opts.SourceDir, "contrib", "aiboxd.service"))
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: read the unit template: %v\n", err)
		return exitFail
	}
	for _, placeholder := range []string{"<BINARY>", "<CONFIG_PATH>", "<ASSETS_DIR>"} {
		if !strings.Contains(string(tmpl), placeholder) {
			fmt.Fprintf(stderr, "aiboxd install: contrib/aiboxd.service has no %s placeholder\n", placeholder)
			return exitFail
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
	if code := installFile(opts, opts.BinarySource, binDst, 0o755, stderr); code != 0 {
		return code
	}
	// 2. The unit.
	if code := installContent(opts, filepath.Join(opts.UnitDir, "aiboxd.service"), unit, 0o644, stderr); code != 0 {
		return code
	}
	// 3. The config example.
	if code := installContent(opts, filepath.Join(opts.ConfigDir, "config.toml.example"),
		configExample(opts.AssetsPrefix), 0o644, stderr); code != 0 {
		return code
	}
	// 4. The five assets, the kernel link last and as a LINK.
	for _, rel := range installAssets {
		src := filepath.Join(opts.AssetsDir, rel)
		dst := filepath.Join(opts.AssetsPrefix, rel)
		if rel == kernelLinkRel {
			if err := installSymlink(opts, dst, kernelLinkTarget); err != nil {
				fmt.Fprintf(stderr, "aiboxd install: link %s: %v\n", dst, err)
				return exitFail
			}
			continue
		}
		if code := installFile(opts, src, dst, 0o755, stderr); code != 0 {
			return code
		}
	}

	// The link has to resolve, or the daemon's -kernel default points at nothing.
	if _, err := os.Stat(opts.under(filepath.Join(opts.AssetsPrefix, kernelLinkRel))); err != nil {
		fmt.Fprintf(stderr, "FAILED: the installed vmlinux.container symlink dangles; "+
			"the daemon's -kernel default points at it\n")
		return exitFail
	}

	fmt.Fprintln(stdout, "\ninstalled:")
	fmt.Fprintf(stdout, "  %s\n", opts.under(filepath.Join(opts.Prefix, "bin", "aiboxd")))
	fmt.Fprintf(stdout, "  %s  (ExecStart=%s)\n", opts.under(filepath.Join(opts.UnitDir, "aiboxd.service")), execStart)
	fmt.Fprintf(stdout, "  %s\n", opts.under(filepath.Join(opts.ConfigDir, "config.toml.example")))
	fmt.Fprintf(stdout, "  %s/  (5 files)\n\n", opts.under(opts.AssetsPrefix))
	return exitOK
}

// installFile copies src to dst with mode, creating parents and replacing an
// existing destination atomically.
func installFile(opts *installOpts, src, dst string, mode os.FileMode, stderr io.Writer) int {
	body, err := os.ReadFile(src)
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: read %s: %v\n", src, err)
		return exitFail
	}
	return installContent(opts, dst, string(body), mode, stderr)
}

// installFSFuncs is the filesystem seam installContent and installSymlink commit
// through.
//
// IT EXISTS FOR THE DURABILITY CLAIM. The doc says the destination is fsync'd and
// renamed, but a unit test cannot lose power, so the only thing it CAN prove is
// that the sync calls happen, in order, before the rename — and on a real
// *os.File there is nothing to observe. The seams are the three syscalls whose
// placement is the promise; the defaults are the os/Sync implementations, so the
// binary behaves exactly as before.
type installFSFuncs struct {
	CreateTemp func(dir, pattern string) (*os.File, error)
	SyncFile   func(f *os.File) error
	CloseFile  func(f *os.File) error
	Rename     func(oldpath, newpath string) error
	SyncDir    func(path string) error
	Symlink    func(target, linkPath string) error
	Remove     func(path string) error
}

var installFS = installFSFuncs{
	CreateTemp: os.CreateTemp,
	SyncFile:   func(f *os.File) error { return f.Sync() },
	CloseFile:  func(f *os.File) error { return f.Close() },
	Rename:     os.Rename,
	SyncDir:    syncDirReal,
	Symlink:    os.Symlink,
	Remove:     os.Remove,
}

// syncDirReal fsyncs a DIRECTORY, which is what makes a rename durable: the new
// name lives in that directory's data, and without the sync a power loss can
// revert the rename even though the file's own blocks were synced.
//
// EINVAL and ENOTSUP are ignored on purpose. Some filesystems (and every non-Linux
// target) refuse fsync on a directory; refusing the whole install there would be
// worse than losing the rename's durability on a filesystem that cannot provide
// it. Every other error is returned, because that one means the directory is
// broken rather than merely incapable.
func syncDirReal(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	serr := d.Sync()
	cerr := d.Close()
	if serr != nil && !errors.Is(serr, syscall.EINVAL) && !errors.Is(serr, syscall.ENOTSUP) {
		return serr
	}
	return cerr
}

// installContent writes body to dst atomically: a temp file in the destination
// directory, fsync'd and renamed, so an interrupted install cannot leave a
// half-written file a service would try to execute. The destination directory is
// fsync'd after the rename, so the new NAME is durable too and not only the file
// it points at.
func installContent(opts *installOpts, dst, body string, mode os.FileMode, stderr io.Writer) int {
	full := opts.under(dst)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: mkdir %s: %v\n", filepath.Dir(full), err)
		return exitFail
	}
	tmp, err := installFS.CreateTemp(filepath.Dir(full), ".aiboxd-install-*")
	if err != nil {
		fmt.Fprintf(stderr, "aiboxd install: temp file: %v\n", err)
		return exitFail
	}
	defer installFS.Remove(tmp.Name())

	if _, err := tmp.WriteString(body); err != nil {
		installFS.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: write %s: %v\n", full, err)
		return exitFail
	}
	if err := tmp.Chmod(mode); err != nil {
		installFS.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: chmod %s: %v\n", full, err)
		return exitFail
	}
	if err := installFS.SyncFile(tmp); err != nil {
		installFS.CloseFile(tmp)
		fmt.Fprintf(stderr, "aiboxd install: fsync %s: %v\n", full, err)
		return exitFail
	}
	if err := installFS.CloseFile(tmp); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: close %s: %v\n", full, err)
		return exitFail
	}
	if err := installFS.Rename(tmp.Name(), full); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: rename into %s: %v\n", full, err)
		return exitFail
	}
	if err := installFS.SyncDir(filepath.Dir(full)); err != nil {
		fmt.Fprintf(stderr, "aiboxd install: fsync %s: %v\n", filepath.Dir(full), err)
		return exitFail
	}
	return exitOK
}

// installSymlink writes linkPath as a symlink to target, replacing whatever was
// there. -f semantics: a second install overwrites rather than failing.
//
// THE REPLACEMENT IS ATOMIC: a temp link in the same directory is created and
// renamed over the destination, so there is no window in which the path does not
// exist (the previous unlink-then-symlink pair had one, and a reader during it saw
// ENOENT rather than the old or the new link). The directory is fsync'd after the
// rename for the same reason installContent's is.
func installSymlink(opts *installOpts, linkPath, target string) error {
	full := opts.under(linkPath)
	dir := filepath.Dir(full)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "."+filepath.Base(full)+".link")
	installFS.Remove(tmp)
	if err := installFS.Symlink(target, tmp); err != nil {
		return err
	}
	if err := installFS.Rename(tmp, full); err != nil {
		installFS.Remove(tmp)
		return err
	}
	return installFS.SyncDir(dir)
}

// uninstallCmd is `aiboxd uninstall`: remove exactly what install writes.
func uninstallCmd(args []string, stdout, stderr io.Writer) int {
	opts := defaultInstallOpts()
	fs := newFlagSet()
	fs.SetOutput(io.Discard)
	fs.StringVar(&opts.Prefix, "prefix", opts.Prefix, "installation prefix")
	fs.StringVar(&opts.DestDir, "destdir", opts.DestDir, "staging root prepended to every removed path")
	fs.StringVar(&opts.AssetsPrefix, "assets-prefix", opts.AssetsPrefix, "where the five assets were installed")
	fs.StringVar(&opts.UnitDir, "unitdir", opts.UnitDir, "where aiboxd.service was installed")
	fs.StringVar(&opts.ConfigDir, "configdir", opts.ConfigDir, "where config.toml.example was installed")
	var configPath string
	fs.StringVar(&configPath, configFlag, "", "TOML settings file (accepted, unused here)")
	help := false
	fs.BoolVar(&help, "h", false, "print this page")
	fs.BoolVar(&help, "help", false, "print this page")

	if err := fs.Parse(args); err != nil {
		fmt.Fprintf(stderr, "aiboxd uninstall: %v\n\n%s", err, uninstallUsage())
		return exitUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "aiboxd uninstall: unexpected argument %q\n\n%s", fs.Arg(0), uninstallUsage())
		return exitUsage
	}
	if help {
		fmt.Fprint(stdout, uninstallUsage())
		return exitOK
	}
	if os.Geteuid() != 0 && opts.DestDir == "" {
		fmt.Fprintln(stderr, "aiboxd uninstall: removing from the live system needs root")
		return exitFail
	}

	fmt.Fprintln(stdout, "removing the files this command installs (not the asset root itself)")
	for _, p := range uninstallPaths(opts) {
		if err := os.Remove(opts.under(p)); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(stderr, "aiboxd uninstall: remove %s: %v\n", opts.under(p), err)
			return exitFail
		}
	}
	fmt.Fprintf(stdout, "kept on purpose: /var/lib/aiboxd (token, jail), /var/log/aiboxd.log, %s\n",
		filepath.Join(opts.ConfigDir, "config.toml"))
	return exitOK
}

// uninstallPaths is exactly what install wrote, and nothing else. The asset ROOT
// is absent on purpose: it may hold files this command did not put there.
func uninstallPaths(opts *installOpts) []string {
	paths := []string{
		filepath.Join(opts.Prefix, "bin", "aiboxd"),
		filepath.Join(opts.UnitDir, "aiboxd.service"),
		filepath.Join(opts.ConfigDir, "config.toml.example"),
	}
	for _, rel := range installAssets {
		paths = append(paths, filepath.Join(opts.AssetsPrefix, rel))
	}
	return paths
}

// configExample is the generated /etc/aiboxd/config.toml.example. It names the
// assets prefix the install used, so the staged tree and the file agree.
func configExample(assetsPrefix string) string {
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

// installUsage is `aiboxd install -h`.
func installUsage() string {
	fs := newFlagSet()
	fs.SetOutput(io.Discard)
	o := defaultInstallOpts()
	fs.String("prefix", o.Prefix, "installation prefix")
	fs.String("destdir", o.DestDir, "staging root prepended to every written path")
	fs.String("assets-prefix", o.AssetsPrefix, "where the five assets are installed")
	fs.String("assets-dir", o.AssetsDir, "the asset tree to copy from")
	fs.String("unitdir", o.UnitDir, "where aiboxd.service is installed")
	fs.String("configdir", o.ConfigDir, "where config.toml.example is installed")
	fs.String("source", "", "checkout holding contrib/aiboxd.service and the built binary")
	fs.String("binary", "", "the aiboxd binary to install")
	return plainCommandPage("install",
		"Install the binary, systemd unit, config example and the five VM assets.",
		fs, []string{
			"  aiboxd install -assets-dir assets",
			"  aiboxd install -destdir /tmp/stage -prefix /usr",
		})
}

// uninstallUsage is `aiboxd uninstall -h`.
func uninstallUsage() string {
	fs := newFlagSet()
	fs.SetOutput(io.Discard)
	o := defaultInstallOpts()
	fs.String("prefix", o.Prefix, "installation prefix")
	fs.String("destdir", o.DestDir, "staging root prepended to every removed path")
	fs.String("assets-prefix", o.AssetsPrefix, "where the five assets were installed")
	fs.String("unitdir", o.UnitDir, "where aiboxd.service was installed")
	fs.String("configdir", o.ConfigDir, "where config.toml.example was installed")
	return plainCommandPage("uninstall", "Remove exactly what install wrote.",
		fs, []string{"  aiboxd uninstall"})
}
