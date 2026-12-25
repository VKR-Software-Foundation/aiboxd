package install

import (
	"fmt"
	"io"

	"aiboxd/internal/adapters/outbound/host/install/config"
	"aiboxd/internal/adapters/outbound/host/install/options"
	"aiboxd/internal/adapters/outbound/host/install/preflight"
	"aiboxd/internal/adapters/outbound/host/install/write"
	"aiboxd/internal/adapters/outbound/network/firewall"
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

// resolvedFirewallBackend probes the host for the firewall frontend and returns
// the value written into config.toml.
//
// IT NEVER FAILS THE INSTALL, and that is the whole point of this wrapper. A
// `-backend=fake` install needs no firewall at all (fake runs no network), and a
// host that will get iptables later must still be installable now — the same
// bargain a missing systemctl strikes one step later. Detection failure is a
// warning on stderr naming both tools, and the value written is "auto" so the
// daemon probes again at start instead of being pinned to a frontend that is not
// installed.
//
// The warning deliberately says nothing about WRITING. Whether the value reaches
// a file depends on later steps (a config that already names the key keeps it),
// so what was written is reported at the write site by reportFirewallBackend,
// where it is known to be true.
//
// The preference and the reason for it live in firewall.Detect; this function
// only decides what to do with a failure.
func resolvedFirewallBackend(opts *Opts, stderr io.Writer) string {
	backend, _ := detectFirewallBackend(opts, stderr)
	return backend
}

// detectFirewallBackend is resolvedFirewallBackend plus the fact of whether the
// value was FALLBACK rather than detected, which is what lets the write site
// describe the write accurately.
func detectFirewallBackend(opts *Opts, stderr io.Writer) (backend string, fallback bool) {
	detected, err := firewall.Detect(options.LookPath(opts))
	if err != nil {
		fmt.Fprintf(stderr, "warning: aiboxd install: %v\n", err)
		return config.FirewallBackendAuto, true
	}
	return detected, false
}

// reportFirewallBackend says what was written into path, and says WHY when the
// value is the fallback. It is called only from a branch that wrote the file, so
// the line cannot claim a write that did not happen.
func reportFirewallBackend(stderr io.Writer, path, backend string, fallback bool) {
	if fallback {
		fmt.Fprintf(stderr, "warning: wrote firewall-backend = %q to %s; the daemon probes the host at start\n",
			backend, path)
		return
	}
	fmt.Fprintf(stderr, "wrote firewall-backend = %q to %s from this host's frontends\n", backend, path)
}

// ConfigExample is the generated /etc/aiboxd/config.toml.example: the fake
// backend and the probed-or-auto firewall setting. It shapes the file without
// touching the host; install itself probes and writes what it found.
func ConfigExample(assetsPrefix string) string {
	return config.ExampleWithPaths(assetsPrefix, options.DefaultStateDir, options.DefaultLogFile,
		options.BackendFake, config.FirewallBackendAuto)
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
