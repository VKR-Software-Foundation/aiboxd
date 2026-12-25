// Package boot is the firecracker launch path: stage the jail, write the VMM
// config, exec the jailer, take the machine ref from the pid file the jailer
// writes, and assert confinement before returning the machine.
//
// The order is the demo's (demo/jailer-net/run.sh): stage the jail, write the
// config, launch the jailer, wait for the pid file, verify the VMM is confined.
// Nothing here matches on the process table: the confinement check reads
// /proc/<pid> through the jail package's checker.
//
// It is ONE component with one entry point, Boot, which returns the
// sandbox.Machine handle. Machine accessors are a second file so a reader can see
// what the handle carries without reading the launch.
package boot

import (
	bootconfig "aiboxd/internal/adapters/outbound/runtime/firecracker/boot/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/boot/launch"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/boot/stage"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/jail"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/proc"
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"fmt"
)

// Booter launches one VM per call.
//
// It holds its Config, the launcher that tracks the launches it has witnessed,
// and the post-start confinement check. The launcher state exists because the
// jailer's exit status is the only way
// to report a failed boot promptly: Boot must not wait out its budget for a pid
// file that will never come. It is not a process table — nothing here matches on
// argv.
type Booter struct {
	cfg      config.Config
	launcher *launch.Launcher
	// confinement is the post-start check Boot runs before returning a
	// machine. It is a field so a test can substitute a fixture /proc view;
	// production uses the jail.Checker wired in New.
	confinement func(ref model.MachineRef, sandboxID, hostTree string) error
}

// New validates cfg and returns a Booter.
//
// It returns an error for the same reason config.New does: the jailer and exec
// paths are the injection seam, so an unset one is a wiring bug caught at
// construction rather than at the first boot. It touches neither the filesystem
// nor the process table.
func New(cfg config.Config) (*Booter, error) {
	valid, err := config.New(cfg)
	if err != nil {
		return nil, err
	}
	checker := jail.New(valid.RunUID, valid.RunGID)
	return &Booter{cfg: valid, launcher: launch.New(valid), confinement: checker.CheckConfinement}, nil
}

// Config returns the validated configuration this booter was built with.
func (b *Booter) Config() config.Config { return b.cfg }

// SetJailerEnv replaces the extra environment handed to the jailer.
//
// It exists for the same reason Config.JailerEnv does: the only way to exercise
// the launch path without root and without either real binary is to run a script
// in their place. Production never calls it.
func (b *Booter) SetJailerEnv(env []string) {
	b.cfg.JailerEnv = env
	b.launcher.SetJailerEnv(env)
}

// SetChown replaces the ownership seam for the staged jail.
func (b *Booter) SetChown(chown func(path string, uid, gid int) error) {
	b.cfg.Chown = chown
	b.launcher.SetChown(chown)
}

// SetJailerPath replaces the jailer binary, so a test can point Boot at a path
// that cannot be started.
func (b *Booter) SetJailerPath(path string) {
	b.cfg.JailerPath = path
	b.launcher.SetJailerPath(path)
}

// SetResourceLimit replaces the jailer's --resource-limit value for subsequent
// boots.
func (b *Booter) SetResourceLimit(limit string) {
	b.cfg.ResourceLimit = limit
	b.launcher.SetResourceLimit(limit)
}

// SetConfinementCheck replaces the Boot-time confinement assertion.
//
// It exists for the same reason the other seams do: the check reads /proc, and
// no unprivileged test can create a real chrooted VMM. Production uses the
// jail.Checker wired in New; tests supply a checker over a fixture /proc.
func (b *Booter) SetConfinementCheck(check func(ref model.MachineRef, sandboxID, hostTree string) error) {
	b.confinement = check
}

// Reap waits for the jailer and records its exit status on its watch.
func (b *Booter) Reap(w *launch.Watch) { b.launcher.Reap(w) }

// SetPending installs w as the tracked launch for id.
func (b *Booter) SetPending(id string, w *launch.Watch) { b.launcher.SetPending(id, w) }

// Pending returns the tracked launch for id, if any.
func (b *Booter) Pending(id string) (*launch.Watch, bool) { return b.launcher.Pending(id) }

// PendingCount is the number of launches currently tracked.
func (b *Booter) PendingCount() int { return b.launcher.PendingCount() }

// Boot implements sandbox.Runtime.
//
// Every failure after the jail has been staged removes the staged tree before
// returning. The staged kernel and rootfs are ~196 MiB per attempt, and a create
// that fails here is not going to be stopped by anyone: the caller never
// received a machine handle, so Stop cannot be its cleanup. The error text
// carries the VMM's own tail (see JailerExited and AwaitFailed), so removing the
// files does not also remove the explanation.
//
// The steps themselves live in boot/config (the generated config and the spec
// validation), boot/stage (the jail copies), boot/launch (the jailer, its pid
// file and the failure cleanup) and jail (the confinement check); this function
// is the order they run in.
func (b *Booter) Boot(ctx context.Context, spec ports.BootSpec) (ports.Machine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := config.Validate(spec); err != nil {
		return nil, err
	}
	if err := stage.Stage(b.cfg, spec); err != nil {
		// StageOne can fail midway: whatever it already copied is this
		// attempt's and nothing else's.
		return nil, cleanupAfterFailedBoot(b.cfg, spec.SandboxID, err)
	}
	cfg := bootconfig.Build(spec, b.cfg.KernelArg, b.cfg.RootFSArg, b.cfg.WritableArg)
	if err := bootconfig.Write(b.cfg.JailRoot(spec.SandboxID), cfg); err != nil {
		return nil, cleanupAfterFailedBoot(b.cfg, spec.SandboxID, err)
	}
	w, err := b.launcher.Launch(spec)
	if err != nil {
		// Launch is where the cleanup responsibility changes hands: BEFORE
		// cmd.Start nothing of this attempt is running, so the tree goes;
		// after it, Launch either reaped the child itself or returned a watch
		// the caller owns (see Launch's doc).
		if w == nil {
			err = cleanupAfterFailedBoot(b.cfg, spec.SandboxID, err)
		}
		return nil, err
	}
	ref, err := b.launcher.AwaitPidFile(ctx, spec.SandboxID, w, launch.WaitOptions{})
	// The launch handle is only needed until the pid file has been read; after
	// that the pid it names is the machine's identity and Stop needs no
	// bookkeeping. It is dropped on both paths: holding one per attempt would
	// grow without bound in a long-lived daemon, and the waiter goroutine only
	// ever updates an entry the map still holds (see launch).
	b.launcher.ForgetLaunch(spec.SandboxID, w)
	if err != nil {
		// Nobody received a handle, so this is the last chance to stop the
		// process: reap the jailer if it is already gone, otherwise kill and
		// reap it, and remove the tree. AwaitFailed reports what could not be
		// stopped, and keeps the jail in that case the way Stop does.
		return nil, b.launcher.AwaitFailed(ctx, spec.SandboxID, w, err)
	}
	// Confinement is enforced fail-closed after the pid file names the VMM and
	// before any caller can receive a machine. A mismatch kills the VMM, awaits
	// it, and removes the staged tree through the same cleanup path as a failed
	// launch.
	var checkErr error
	if b.confinement == nil {
		checkErr = fmt.Errorf("firecracker: confinement check is not wired")
	} else if err := b.confinement(ref, spec.SandboxID, b.cfg.ChrootBase); err != nil {
		checkErr = fmt.Errorf("firecracker: confinement check failed: %w", err)
	}
	if checkErr != nil {
		return nil, b.launcher.AwaitFailed(ctx, spec.SandboxID, w, checkErr)
	}
	return &Machine{
		ref: ref,
		// The paths the VMM WROTE, not the names the caller passed: the serial
		// log is inside the jail root and the jailer's stderr is beside it, so
		// the adapter is the only layer that can resolve either.
		consolePaths: b.cfg.ConsoleLogPaths(spec.SandboxID, spec.ConsoleLogPaths),
		vsock:        b.cfg.VsockPath(spec.SandboxID),
		network:      spec.Network,
		// The directory this adapter staged, carried on the handle so Stop can
		// remove it. It is the sandbox level, not the jail root: the ~196 MiB
		// kernel and rootfs copies live above root/.
		jailDir:    b.cfg.SandboxDir(spec.SandboxID),
		cgroupRoot: b.cfg.CgroupRoot(),
		// The HOST artifact the jail copy was staged from. The guest's writes
		// land in the jail copy, so Stop needs this to put them back before it
		// removes the tree; "" means the spec had no writable drive.
		hostWritable: spec.WritablePath,
	}, nil
}

// cleanupAfterFailedBoot removes the staged jail tree and any per-VM cgroup
// leaf the jailer may have created, joining a tree-cleanup failure onto the
// boot error while preserving errors.Is on the original. A cgroup-cleanup
// failure is non-fatal: the original boot error is what the caller needs.
func cleanupAfterFailedBoot(cfg config.Config, sandboxID string, err error) error {
	if cleanupErr := proc.RemoveJailTree(cfg.SandboxDir(sandboxID)); cleanupErr != nil {
		return fmt.Errorf("%w (cleanup: %v)", err, cleanupErr)
	}
	_ = proc.RemoveCgroup(cfg, sandboxID)
	return err
}
