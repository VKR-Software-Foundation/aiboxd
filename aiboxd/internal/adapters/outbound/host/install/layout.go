package install

import (
	"os"
	"path/filepath"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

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
	// Backend is the daemon backend written into config.toml: "fake" or "real".
	// Empty resolves to "fake".
	Backend string
	// BackendSet records that the operator named -backend explicitly, so an
	// existing config.toml's backend line is rewritten instead of left alone.
	BackendSet bool
	// BinarySource is the already-built aiboxd to install. Empty means the
	// running executable (the command surface fills this in).
	BinarySource string
	// Purge makes uninstall also remove config.toml, the daemon state tree and
	// its log file. False keeps them, which is the default uninstall contract.
	Purge     bool
	FetchDeps fetch.Deps                          // fetch deps for the arch check; zero is production
	FS        *FSOps                              // filesystem seam; nil means real os operations
	SameFile  func(os.FileInfo, os.FileInfo) bool // directory identity check; nil means os.SameFile
	// Systemd runs one systemctl argument sequence. Nil means the real
	// systemctl via exec.LookPath and exec.Command, with no shell.
	Systemd func(args ...string) error
	// LookupGroup resolves a group name to its gid. Nil means os/user.LookupGroup.
	LookupGroup func(string) (int, error)
	// GroupAdd creates a group. Nil means `groupadd --force <name>` via
	// exec.LookPath and exec.Command, with no shell.
	GroupAdd func(name string) error
	// Progress configures copy progress rendering; the zero value detects from
	// stderr (inert for a non-file writer).
	Progress fetch.ProgressConfig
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
		Backend:      BackendFake,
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
