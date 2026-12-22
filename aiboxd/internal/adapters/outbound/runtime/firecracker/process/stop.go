// Package process is Stop and Diagnose: what the adapter does to a machine it
// already booted.
//
// It applies the shared liveness rule from firecracker/proc (a signal-0 probe
// plus a /proc/<pid>/status state read, never a process-table match) and the
// evidence rule (a tree whose process would not die is kept, because it is what
// explains why).
package process

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/proc"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"errors"
	"fmt"
	"path/filepath"
)

// Controller stops and diagnoses machines over one config, for the layout (the
// jail directory) it staged.
type Controller struct {
	cfg config.Config
}

// New returns a Controller for cfg. It touches nothing at construction: a
// controller is the adapter's handle to machines, not a machine itself.
func New(cfg config.Config) *Controller { return &Controller{cfg: cfg} }

// ErrMachineNotOurs is returned by Stop for a handle this adapter did not boot.
//
// It is checked rather than assumed: a foreign handle means the composition root
// wired two runtimes together, and silently reporting success would leave a VM
// running that nobody can find again.
var ErrMachineNotOurs = errors.New("firecracker: machine was not booted by this runtime")

// ErrProcessSurvived is re-exported for callers of this package; it lives in
// config because the boot path refuses with it too.
var ErrProcessSurvived = config.ErrProcessSurvived

// Stop implements sandbox.Runtime.
//
// THE ORDER IS THE CONTRACT, in four steps:
//
//  1. Refuse a handle this adapter did not boot.
//  2. Signal the pid from the handle's Ref — from the jailer's pid file, never
//     from a process-table match — and treat ESRCH as already gone.
//  3. Confirm the pid is gone. Only then is the jail tree removed.
//  4. Remove the jail tree.
//
// Step 2 must not delete anything and step 3 must pass before step 4 runs: a
// kill that fails leaves the jail tree in place, because the tree is the
// evidence. Removing it after a failed kill would delete the staged fc.json and
// the fc-stderr.log that explain the failure, and the running VMM's rootfs would
// be unlinked out from under it.
//
// A VM that already exited is success: ESRCH at step 2 means gone, so step 3
// passes trivially and step 4 still cleans up. That is the property that keeps
// Stop idempotent — the second call finds ESRCH and an absent tree, and removes
// nothing further.
func (c *Controller) Stop(ctx context.Context, m ports.Machine) error {
	if m == nil {
		return fmt.Errorf("%w: nil machine", config.ErrInvalidRef)
	}
	ref := m.Ref()
	pid := int(ref)
	if pid <= 0 {
		return fmt.Errorf("%w: %d", config.ErrInvalidRef, ref)
	}
	// The jail directory is the runtime's own field. A handle from another
	// runtime is a wiring bug, not something to guess a path for.
	fm, ok := m.(*boot.Machine)
	if !ok {
		return fmt.Errorf("%w: %T", ErrMachineNotOurs, m)
	}

	if err := proc.Kill(pid, "stop"); err != nil {
		// Nothing was removed and nothing will be: step 3 never ran.
		return err
	}

	if err := proc.AwaitGone(ctx, pid); err != nil {
		// The process outlived the signal. Keep the tree: it is the evidence.
		return fmt.Errorf("%w: pid %d (jail %s kept for diagnosis)", err, pid, fm.JailDir())
	}

	if err := proc.RemoveJailTree(fm.JailDir()); err != nil {
		return err
	}
	// The VMM is gone and the jail tree is removed, so the per-VM cgroup leaf
	// can go too. Stop has no logger and a cleanup failure is non-fatal: the
	// VM is stopped and a lingering empty cgroup directory is a warning, not a
	// reason to report a failed stop. Only machines booted with cgroups carry
	// a cgroup root, so handles from tests or older boots never touch the host.
	if fm.CgroupRoot() != "" {
		_ = proc.RemoveCgroup(c.cfg, filepath.Base(fm.JailDir()))
	}
	return nil
}
