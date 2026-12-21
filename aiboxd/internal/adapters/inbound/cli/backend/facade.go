package backend

import (
	"context"
	"os"

	"aiboxd/internal/adapters/inbound/cli/backend/preflight"
	"aiboxd/internal/adapters/inbound/cli/backend/sweep"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/outbound/host"
	"aiboxd/internal/composition/wiring"
	"aiboxd/internal/shared/kernel"
)

// Open constructs the adapters for backendName. It is the slice root's entry to
// the adapter constructor in composition/wiring.
func Open(backendName string, opts *options.Options, policy kernel.UserGroupPolicy, dns []string, hostHard uint64) (Adapters, error) {
	return wiring.Open(backendName, RealConfigFrom(opts, policy, dns, hostHard))
}

// RealConfigFrom translates the CLI's parsed options into the composition
// root's RealConfig. It lives here, not in options, because options must not
// import composition/wiring.
func RealConfigFrom(opts *options.Options, policy kernel.UserGroupPolicy, dns []string, hostHard uint64) wiring.RealConfig {
	return wiring.RealConfig{
		ArtifactsRoot:   opts.CacheDir(),
		KernelPath:      opts.KernelPath(),
		GuestRootFSPath: opts.RootFSPath(),
		UserGroupPolicy: policy,
		Resolvers:       dns,
		JailerPath:      opts.JailerPath(),
		ExecPath:        opts.FirecrackerPath(),
		ChrootBase:      opts.ChrootBase(),
		NetNSDir:        opts.NetNSDir(),
		RunUID:          uint32(opts.VMMUID()),
		RunGID:          uint32(opts.VMMGID()),
		NoFileLimit: wiring.NoFileLimitString(
			options.JailerNoFile(uint64(opts.VMMNoFile()), uint64(opts.VMMNoFileCeiling()), hostHard),
		),
	}
}

// Preflight is the daemon's startup check.
func Preflight(backend string, capacity uint64, memMiBPerVM uint64, h host.Host) ([]host.Advisory, error) {
	return preflight.Preflight(backend, capacity, memMiBPerVM, h)
}

// OrphanSweeper is the narrow local view of firecracker.Runtime the startup
// gate needs.
type OrphanSweeper = sweep.OrphanSweeper

// NetNSReconciler is the narrow local view of network.Network the startup gate
// needs.
type NetNSReconciler = sweep.NetNSReconciler

// SweepRecorder is the narrow view of sandbox.ArtifactStore the artifact sweep
// needs.
type SweepRecorder = sweep.SweepRecorder

// StartupSweep takes the chroot-base lock and, on the real backend, sweeps
// orphaned jails.
func StartupSweep(ctx context.Context, backend, chrootBase string, sweeper OrphanSweeper, netns NetNSReconciler) error {
	return sweep.StartupSweep(ctx, backend, chrootBase, sweeper, netns)
}

// StartupSweepLogged is StartupSweep with the log sink as a parameter.
func StartupSweepLogged(ctx context.Context, backend, chrootBase string, sweeper OrphanSweeper, log func(string, ...any), netns NetNSReconciler) (*os.File, error) {
	return sweep.StartupSweepLogged(ctx, backend, chrootBase, sweeper, log, netns)
}

// StartupArtifactSweep reclaims sandbox and snapshot directories in the artifact
// store that no live sandbox and no existing snapshot names.
func StartupArtifactSweep(ctx context.Context, store SweepRecorder, liveSandboxes, liveSnapshots []string, log func(string, ...any)) error {
	return sweep.StartupArtifactSweep(ctx, store, liveSandboxes, liveSnapshots, log)
}

// LockFile opens path and takes an exclusive, non-blocking flock on it.
func LockFile(path string) (*os.File, error) {
	return sweep.LockFile(path)
}
