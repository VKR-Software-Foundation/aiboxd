// Package boot is the firecracker launch path: stage the jail, write the VMM
// config, exec the jailer, and take the machine ref from the pid file the jailer
// writes.
//
// The order is the demo's (demo/jailer-net/run.sh): stage the jail, write the
// config, launch the jailer, wait for the pid file. Nothing here reads the
// process table.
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
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
)

// Booter launches one VM per call.
//
// It holds only its Config and the launcher that tracks the launches it has
// witnessed. The state exists because the jailer's exit status is the only way
// to report a failed boot promptly: Boot must not wait out its budget for a pid
// file that will never come. It is not a process table — nothing here matches on
// argv.
type Booter struct {
	cfg      config.Config
	launcher *launch.Launcher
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
	return &Booter{cfg: valid, launcher: launch.New(valid)}, nil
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
// validation), boot/stage (the jail copies) and boot/launch (the jailer, its pid
// file and the failure cleanup); this function is the order they run in.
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
		_ = launch.RemoveJailTree(b.cfg.SandboxDir(spec.SandboxID))
		return nil, err
	}
	cfg := bootconfig.Build(spec, b.cfg.KernelArg, b.cfg.RootFSArg, b.cfg.WritableArg)
	if err := bootconfig.Write(b.cfg.JailRoot(spec.SandboxID), cfg); err != nil {
		_ = launch.RemoveJailTree(b.cfg.SandboxDir(spec.SandboxID))
		return nil, err
	}
	w, err := b.launcher.Launch(spec)
	if err != nil {
		// Launch is where the cleanup responsibility changes hands: BEFORE
		// cmd.Start nothing of this attempt is running, so the tree goes;
		// after it, Launch either reaped the child itself or returned a watch
		// the caller owns (see Launch's doc).
		if w == nil {
			_ = launch.RemoveJailTree(b.cfg.SandboxDir(spec.SandboxID))
		}
		return nil, err
	}
	ref, err := b.launcher.AwaitPidFile(ctx, spec.SandboxID, w)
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
		jailDir: b.cfg.SandboxDir(spec.SandboxID),
	}, nil
}

// processExists reports whether pid is signalable.
//
// This is the same liveness rule boot/launch and process use; it lives here too
// because Diagnose reads liveness without going through the launcher, and the
// duplicated proc helpers are extracted in a separate change.
func processExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	// EPERM means it exists but belongs to another uid, which is not gone.
	return err == nil || errors.Is(err, syscall.EPERM)
}

// isZombie reports whether pid has exited and is awaiting reaping, read from
// /proc/<pid>/status. It is liveness only, never identity: no argv or command
// name is inspected, so this cannot become the process-table match that
// constraint 1 forbids.
func isZombie(pid int) bool {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		// The process is gone: treat a missing status file as gone.
		return true
	}
	const key = "State:"
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, key) {
			continue
		}
		state := strings.Fields(strings.TrimSpace(line[len(key):]))
		if len(state) == 0 {
			return false
		}
		// status(5) prints "State:<TAB>Z (zombie)" / "X (dead)". The letter is
		// the field, not the whole value; comparing the untokenised remainder
		// to "Z" never matches, which made every zombie look alive.
		return state[0] == "Z" || state[0] == "X"
	}
	return false
}
