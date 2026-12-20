package options

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"aiboxd/internal/contexts/sandbox"
)

// This file is the two things the daemon checks on the HOST before it serves:
// that the asset tree a real backend needs is present, and that the netns
// directory exists.
//
// It is separate from the adapter construction because these are refusals, not
// wiring: they run before anything privileged is opened, so a misspelt
// -assets-dir is answered instead of a half-built jail.

func (o *Options) CapacityOf() (sandbox.MaxSandboxes, error) {
	return sandbox.NewMaxSandboxes(o.maxSandboxes)
}

// requireAsset reports a required path that the real backend needs.
//
// It is a hard failure and never a fallback to the fake: -backend=real that
// quietly ran the doubles would be the same defect class as a stale probe in
// demo/jailer-net/run.sh — a run that reports it tested one thing while it
// tested another. The error names the flag and the path so the fix is obvious.
//
// The path it reports is ABSOLUTE: the DEFAULT paths are resolved against
// -assets-dir when the configuration is built (assetroot.go), and an operator's
// own relative value is resolved here, at check time, so the message shows the
// one directory the stat actually looked in.
//
// The error also names -assets-dir, which is the setting that moves the four
// DEFAULTS. Without it a missing default names a file and nothing that would
// change where it was looked for — the operator would have to know that the
// root exists.
func requireAsset(name, value string) error {
	if value == "" {
		return fmt.Errorf("-backend=real needs %s, which is empty; its default comes from "+
			"-%s, so set that root, or set %s directly", name, assetsDirFlag, name)
	}
	if _, err := os.Stat(value); err != nil {
		abs, aerr := filepath.Abs(value)
		if aerr != nil {
			abs = value
		}
		return fmt.Errorf("-backend=real needs %s=%s (absolute: %s; set -%s to move the "+
			"defaults): %w", name, value, abs, assetsDirFlag, err)
	}
	return nil
}

// realAssets is what the real backend must exist before it is constructed.
// The order is the startup report's order: the binaries first, because a
// missing binary is the cheapest failure to explain.
//
// -netns-dir is NOT on this list, and that is the first-run fix. It is the one
// entry that used to be here that `ip netns` creates itself: a host that has never
// had a network namespace has no /var/run/netns, `ip netns add` creates it on first
// use, and demanding it at startup made the first run on a fresh host an error
// about a directory the very next command would have made. The four real assets are
// unchanged and stay fail-closed; the namespace directory is a runtime prerequisite
// and is handled where the namespace is created (EnsureNetNSDir, called by `run`).
func (o *Options) RealAssets() error {
	if problems := o.RealAssetProblems(); len(problems) > 0 {
		return problems[0]
	}
	return nil
}

// realAssetProblems is every required path that is missing, in startup order.
//
// It exists for `status`, whose whole value over `run` is that it names ALL the
// missing assets: `run` refuses on the first and an operator fixing them one
// restart at a time is the loop this avoids. `realAssets` is this function's first
// element, so the two cannot disagree about which paths are required.
func (o *Options) RealAssetProblems() []error {
	var problems []error
	for _, a := range []struct{ name, value string }{
		{"-jailer", o.jailerPath.value},
		{"-firecracker", o.execPath.value},
		{"-kernel", o.kernelPath.value},
		{"-rootfs", o.rootFSPath.value},
		{"-chroot-base", o.chrootBase},
		{"-cache-dir", o.cacheDir},
	} {
		if err := requireAsset(a.name, a.value); err != nil {
			problems = append(problems, err)
		}
	}
	return problems
}

// EnsureNetNSDir creates dir when it is absent and returns nil when it already
// exists. mkdir is the syscall, passed in so a test can make it fail with the error
// a read-only or root-owned parent produces.
//
// WHY THIS IS HERE AND NOT IN THE NETWORK ADAPTER. The adapter's own rule is that
// its constructor probes nothing ("a constructor that probed the host would turn a
// configuration problem into a create problem", network.New). The alternative
// placement — the adapter creating the directory inside Attach — would put it after
// the boot decision on a path the create use case has already committed to, and on a
// host where it cannot be created the failure would surface as a half-built
// attachment rather than as a startup refusal. The startup check is where every other
// -backend=real prerequisite is answered, so this is a prerequisite and lives with
// them, one level down from the asset list because it is creatable rather than
// required-to-exist.
//
// The remedy is in the error because "permission denied" alone sends the operator to
// the jailer: what they have to do is create it (as root, which is who runs
// -backend=real) or point -netns-dir somewhere they own.
func EnsureNetNSDir(dir string, mkdir func(string, os.FileMode) error) error {
	if dir == "" {
		return fmt.Errorf("-netns-dir is empty; pass the directory `ip netns` keeps its " +
			"namespace handles in, or omit the flag for the default")
	}
	if fi, err := os.Stat(dir); err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("-netns-dir=%s exists and is not a directory: `ip netns` needs a "+
				"directory to hold its handles. Remove it or pass a different -netns-dir", dir)
		}
		return nil
	}
	if err := mkdir(dir, 0o755); err != nil {
		if fi, serr := os.Stat(dir); serr == nil && fi.IsDir() {
			// Another process (two daemons starting together, or `ip netns`)
			// created it between the stat and the mkdir. That is the outcome this
			// function wants, and reporting it as a failure would refuse a start
			// for a race that resolved correctly.
			return nil
		}
		return fmt.Errorf("create -netns-dir=%s: %w. It is where `ip netns` keeps namespace "+
			"handles, and `ip netns add` creates it on first use — so run this as a user who can "+
			"create %s (for the default %s that is root: it is a tmpfs only root may write), or "+
			"pass -netns-dir with a directory this user can create",
			dir, err, filepath.Dir(dir), demoNetNSDir)
	}
	return nil
}

// vmmIDs is the one uid/gid pair the jailer and the TAP owner share.

// RealFlagSet is `run`'s flag set with args applied and the chain NOT run: it is
// the adapter-config view of a fully specified line, for a test that asks a
// question about RESOLUTION rather than about the configuration chain.
//
// It panics on a parse error rather than returning it, because a caller that
// spells its own argv wrong is a bug in the test, not a case to handle.
func RealFlagSet(args ...string) *Options {
	fs := NewFlagSet()
	fs.SetOutput(io.Discard)
	o := RegisterFlags(fs)
	if err := fs.Parse(args); err != nil {
		panic(fmt.Sprintf("RealFlagSet: %v", err))
	}
	if err := o.ResolveDefaultAssets(); err != nil {
		panic(fmt.Sprintf("RealFlagSet: %v", err))
	}
	return o
}
