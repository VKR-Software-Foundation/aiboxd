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
	"aiboxd/internal/contexts/sandbox/ports"
	"aiboxd/internal/infra/runtime/firecracker/config"
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
)

// Booter launches one VM per call.
//
// It holds only its Config and the state of the launches it has witnessed. The
// state exists because the jailer's exit status is the only way to report a
// failed boot promptly: Boot must not wait out its budget for a pid file that
// will never come. It is not a process table — nothing here matches on argv.
type Booter struct {
	cfg config.Config

	mu      sync.Mutex
	pending map[string]*launchWatch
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
	return &Booter{cfg: valid, pending: map[string]*launchWatch{}}, nil
}

// SetJailerEnv replaces the extra environment handed to the jailer.
//
// It exists for the same reason Config.JailerEnv does: the only way to exercise
// the launch path without root and without either real binary is to run a script
// in their place. Production never calls it.
func (b *Booter) SetJailerEnv(env []string) { b.cfg.JailerEnv = env }

// SetChown replaces the ownership seam for the staged jail.
func (b *Booter) SetChown(chown func(path string, uid, gid int) error) { b.cfg.Chown = chown }

// SetJailerPath replaces the jailer binary, so a test can point Boot at a path
// that cannot be started.
func (b *Booter) SetJailerPath(path string) { b.cfg.JailerPath = path }

// Boot implements sandbox.Runtime.
//
// Every failure after the jail has been staged removes the staged tree before
// returning. The staged kernel and rootfs are ~196 MiB per attempt, and a create
// that fails here is not going to be stopped by anyone: the caller never
// received a machine handle, so Stop cannot be its cleanup. The error text
// carries the VMM's own tail (see jailerExited and awaitFailed), so removing the
// files does not also remove the explanation.
//
// The steps themselves live in boot_config.go (the generated config and the spec
// validation), boot_stage.go (the jail copies) and boot_launch.go (the jailer,
// its pid file and the failure cleanup); this function is the order they run in.
func (b *Booter) Boot(ctx context.Context, spec ports.BootSpec) (ports.Machine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := config.Validate(spec); err != nil {
		return nil, err
	}
	if err := b.stage(spec); err != nil {
		// stageOne can fail midway: whatever it already copied is this
		// attempt's and nothing else's.
		_ = removeJailTree(b.cfg.SandboxDir(spec.SandboxID))
		return nil, err
	}
	cfg := buildConfig(spec, b.cfg.KernelArg, b.cfg.RootFSArg, b.cfg.WritableArg)
	if err := writeConfig(b.cfg.JailRoot(spec.SandboxID), cfg); err != nil {
		_ = removeJailTree(b.cfg.SandboxDir(spec.SandboxID))
		return nil, err
	}
	w, err := b.launch(spec)
	if err != nil {
		// launch is where the cleanup responsibility changes hands: BEFORE
		// cmd.Start nothing of this attempt is running, so the tree goes;
		// after it, launch either reaped the child itself or returned a watch
		// the caller owns (see launch's doc).
		if w == nil {
			_ = removeJailTree(b.cfg.SandboxDir(spec.SandboxID))
		}
		return nil, err
	}
	ref, err := b.awaitPidFile(ctx, spec.SandboxID, w)
	// The launch handle is only needed until the pid file has been read; after
	// that the pid it names is the machine's identity and Stop needs no
	// bookkeeping. It is dropped on both paths: holding one per attempt would
	// grow without bound in a long-lived daemon, and the waiter goroutine only
	// ever updates an entry the map still holds (see launch).
	b.forgetLaunch(spec.SandboxID, w)
	if err != nil {
		// Nobody received a handle, so this is the last chance to stop the
		// process: reap the jailer if it is already gone, otherwise kill and
		// reap it, and remove the tree. awaitFailed reports what could not be
		// stopped, and keeps the jail in that case the way Stop does.
		return nil, b.awaitFailed(ctx, spec.SandboxID, w, err)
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

// truncateForRun creates path if absent and empties it, so a run starts with a
// log that only contains what this run wrote.
func truncateForRun(path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// removeJailTree deletes the per-sandbox jail directory. A directory that is
// already gone is success, so Stop stays idempotent.
//
// It removes the SANDBOX directory (<ChrootBase>/<exec-basename>/<id>), not just
// its root, because that is the level holding the ~196 MiB kernel and rootfs
// copies as well as the pid file — the bulk of what leaked.
func removeJailTree(dir string) error {
	if dir == "" {
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("firecracker: remove jail tree %s: %w", dir, err)
	}
	// RemoveAll is quiet about a path it could not make progress on only in
	// some cases; confirm rather than assume, because a silent leak here is the
	// exact bug this exists to fix.
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("firecracker: jail tree %s still exists after removal", dir)
	} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("firecracker: jail tree %s: %w", dir, err)
	}
	return nil
}
