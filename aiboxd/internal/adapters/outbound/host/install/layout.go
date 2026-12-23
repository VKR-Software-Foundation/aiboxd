package install

import (
	"aiboxd/internal/adapters/outbound/host/install/config"
	"aiboxd/internal/adapters/outbound/host/install/options"
	"aiboxd/internal/adapters/outbound/host/install/preflight"
	"aiboxd/internal/adapters/outbound/host/install/write"
)

// The exit codes, matching the rest of the CLI so a caller can tell success
// from failure without parsing English.
const (
	ExitOK   = options.ExitOK
	ExitFail = options.ExitFail
)

// BackendFake and BackendReal are the two daemon backends the installer may
// write into config.toml.
const (
	BackendFake = options.BackendFake
	BackendReal = options.BackendReal
)

// Assets is the five outputs of the asset plan, relative to the asset root.
//
// It is the same set Makefile's INSTALL_ASSETS names, and
// TestInstallTargetPathsAgreeWithTheUnit reads the Makefile to keep the two in
// step. Kept as a var so a test can iterate it rather than restate it.
var Assets = planAssetsFor(&Opts{})

func planAssetsFor(opts *Opts) []string {
	return options.PlanAssets(opts)
}

// kernelLink is the one entry in Assets that is a SYMLINK, and its target inside
// the same directory. It is installed as a symlink on purpose: the daemon's
// -kernel default points at the link, and a second copy of the kernel would
// silently shadow the pinned one.
const (
	kernelLinkRel    = options.KernelLinkRel
	kernelLinkTarget = options.KernelLinkTarget
)

// InstalledAssetsDir is the default asset prefix: where an install puts the five
// assets, and what `aiboxd install`'s own default layout names.
const InstalledAssetsDir = options.InstalledAssetsDir

// Opts is every path an install writes under. The defaults are the Makefile's; a
// test overrides DestDir and the two source paths.
type Opts = options.Opts

// FSOps is the filesystem seam every write of an install commits through.
type FSOps = options.FSOps

// DefaultOpts is the Makefile's default layout, so `aiboxd install` with no flags
// stages the same tree `make install` does.
func DefaultOpts() *Opts {
	return options.DefaultOpts()
}

func resolvedStateDir(opts *Opts) string {
	return options.ResolvedStateDir(opts)
}

func resolvedLogFile(opts *Opts) string {
	return options.ResolvedLogFile(opts)
}

func resolvedBackend(opts *Opts) string {
	return options.ResolvedBackend(opts)
}

func validateBackend(opts *Opts) error {
	return options.ValidateBackend(opts)
}

func resolvedAssetsPrefix(opts *Opts) string {
	return preflight.ResolvedAssetsPrefix(opts)
}

// ConfigExample is the generated /etc/aiboxd/config.toml.example.
func ConfigExample(assetsPrefix string) string {
	return config.ExampleWithPaths(assetsPrefix, options.DefaultStateDir, options.DefaultLogFile, options.BackendFake)
}

// Symlink writes linkPath as a symlink to target, replacing whatever was there.
// -f semantics: a second install overwrites rather than failing.
//
// THE REPLACEMENT IS ATOMIC: a temp link in the same directory is created and
// renamed over the destination, so there is no window in which the path does not
// exist (the previous unlink-then-symlink pair had one, and a reader during it saw
// ENOENT rather than the old or the new link). The directory is fsync'd after the
// rename for the same reason content's is.
//
// The temp link is created directly with symlink(2) at a unique non-existent
// name, retrying on EEXIST; no temp file is pre-created at that name.
func Symlink(opts *Opts, linkPath, target string) error {
	return write.Symlink(opts, linkPath, target)
}
