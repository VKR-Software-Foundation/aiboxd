package options

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"aiboxd/internal/adapters/outbound/host/assets/fetch"
)

// The exit codes, matching the rest of the CLI so a caller can tell success
// from failure without parsing English.
const (
	ExitOK   = 0
	ExitFail = 1
)

// BackendFake and BackendReal are the two daemon backends the installer may
// write into config.toml.
const (
	BackendFake = "fake"
	BackendReal = "real"
)

// kernelLink is the one entry in Assets that is a SYMLINK, and its target inside
// the same directory. It is installed as a symlink on purpose: the daemon's
// -kernel default points at the link, and a second copy of the kernel would
// silently shadow the pinned one.
const (
	KernelLinkRel    = "kata/root/" + fetch.KataMembersDir + fetch.KataKernelLink
	KernelLinkTarget = fetch.KataKernelName
)

// InstalledAssetsDir is the default asset prefix: where an install puts the five
// assets, and what `aiboxd install`'s own default layout names.
const InstalledAssetsDir = "/usr/share/aiboxd/assets"

// defaultStateDir and defaultLogFile are the daemon's default state directory
// and log file, and what uninstall -purge removes when no override is given.
const (
	DefaultStateDir = "/var/lib/aiboxd"
	DefaultLogFile  = "/var/log/aiboxd.log"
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
	// LookPath resolves a binary on PATH for the host probes install runs (the
	// firewall frontends today). Nil means exec.LookPath. Detecting the firewall
	// through this seam is what lets a test install on a host with neither frontend
	// without touching the real PATH.
	LookPath func(string) (string, error)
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
		StateDir:     DefaultStateDir,
		LogFile:      DefaultLogFile,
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
func ResolvedStateDir(opts *Opts) string {
	if opts.StateDir != "" {
		return opts.StateDir
	}
	return DefaultStateDir
}

// resolvedLogFile is LogFile when set, otherwise the daemon's default.
func ResolvedLogFile(opts *Opts) string {
	if opts.LogFile != "" {
		return opts.LogFile
	}
	return DefaultLogFile
}

// resolvedBackend is Backend when set, otherwise the fake backend. A literal
// Opts with an empty field still resolves a valid default.
func ResolvedBackend(opts *Opts) string {
	if opts.Backend != "" {
		return opts.Backend
	}
	return BackendFake
}

// validateBackend refuses a backend other than fake or real before any write.
func ValidateBackend(opts *Opts) error {
	switch b := ResolvedBackend(opts); b {
	case BackendFake, BackendReal:
		return nil
	default:
		return fmt.Errorf("backend %q is not a backend (want %q or %q)", b, BackendFake, BackendReal)
	}
}

// LookPath is the binary probe install uses for the host checks it runs, with
// the seam honoured: a nil LookPath is the real exec.LookPath, exactly as the
// systemctl and groupadd seams fall back to their real implementations.
func LookPath(opts *Opts) func(string) (string, error) {
	if opts.LookPath != nil {
		return opts.LookPath
	}
	return exec.LookPath
}

func PlanAssets(opts *Opts) []string {
	plan := opts.FetchDeps.Plan("")
	out := make([]string, 0, len(plan))
	for _, a := range plan {
		out = append(out, filepath.ToSlash(a.Path))
	}
	return out
}

// runtimeDirs are the directories the daemon needs under its state directory:
// the state root itself, the jail base and the cache directory.
func RuntimeDirs(opts *Opts) []string {
	stateDir := ResolvedStateDir(opts)
	return []string{
		stateDir,
		filepath.Join(stateDir, "jail"),
		filepath.Join(stateDir, "cache"),
	}
}

// purgePaths is what -purge adds: config.toml, the state tree and the log file.
func PurgePaths(opts *Opts) []string {
	return []string{
		filepath.Join(opts.ConfigDir, "config.toml"),
		ResolvedStateDir(opts),
		ResolvedLogFile(opts),
	}
}

// purgeTarget resolves p under DESTDIR and refuses a result that leaves it.
func PurgeTarget(o *Opts, p string) (string, error) {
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
func UninstallPathsFor(opts *Opts, assetsPrefix string) []string {
	paths := []string{
		filepath.Join(opts.Prefix, "bin", "aiboxd"),
		filepath.Join(opts.ResolvedUnitDir(), "aiboxd.service"),
		filepath.Join(opts.ConfigDir, "config.toml.example"),
	}
	if filepath.IsAbs(assetsPrefix) && filepath.Clean(assetsPrefix) == assetsPrefix {
		for _, rel := range PlanAssets(opts) {
			paths = append(paths, filepath.Join(assetsPrefix, rel))
		}
	}
	return paths
}

// rejectSymlinkComponents refuses a symlinked parent component in rel.
func RejectSymlinkComponents(root *os.Root, rel string) error {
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
