package backend

import (
	"context"
	"os"

	"aiboxd/internal/adapters/inbound/cli/backend/adapters"
	"aiboxd/internal/adapters/inbound/cli/backend/preflight"
	"aiboxd/internal/adapters/inbound/cli/backend/sweep"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/outbound/host"
	cmdp "aiboxd/internal/domain/command"
	"aiboxd/internal/shared/kernel"
)

// Open constructs the adapters for backendName. It is the slice root's entry to
// the adapter constructor in adapters.
func Open(backendName string, opts *options.Options, policy kernel.UserGroupPolicy, dns []string, hostHard uint64) (Adapters, error) {
	return adapters.Open(backendName, opts, policy, dns, hostHard)
}

// StdinWriter selects the cmdp.StdinWriter for the backend, or nil when the
// backend has no guest.
func StdinWriter(backendName string, agent cmdp.GuestAgent) cmdp.StdinWriter {
	return adapters.StdinWriter(backendName, agent)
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
