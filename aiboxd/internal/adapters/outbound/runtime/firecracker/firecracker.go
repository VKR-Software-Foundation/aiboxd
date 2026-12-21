// Package firecracker implements sandbox.Runtime with the jailer + Firecracker
// invocation proven by demo/jailer-net/run.sh.
//
// Every constant and every argument order in this package is copied from that
// script, which produced a real boot (jailer confinement, 256 MiB guest,
// guest→host ICMP, TCP exec). Where a value is not obvious the line of the demo
// that fixes it is cited, because the whole point of this adapter is that it
// starts what the demo started and not what its author remembered.
//
// It runs no Firecracker API: the guest's only host surface is the vsock UDS
// under the jail, which is what --no-api exists for (run.sh, the jailer
// invocation's `--config-file /fc.json` / `--no-api` arguments).
//
// THE PACKAGE IS A COMPOSITION. The work lives in six components, each of which
// is readable on its own and imports only config (the leaf) and the slices it
// genuinely shares:
//
//   - config: Config, its construction-time validation, the BootSpec
//     validation, the jail layout helpers and the sentinel errors every
//     component wraps. It launches nothing and reads no /proc.
//   - proc: the shared process, jail-tree and log helpers (liveness, SIGKILL
//     and wait, tree removal, log tails) that boot, process and sweep delegate
//     to.
//   - boot: the launch path — stage the jail, write the VMM config, exec the
//     jailer, take the machine ref from the pid file — and the sandbox.Machine
//     handle it returns.
//   - process: Stop and Diagnose, over a booted machine.
//   - sweep: the startup orphan sweep — the verdict table, the host probes and
//     the ownership proof that licenses a signal.
//   - jail: the confinement check.
//
// This file is the composition: Runtime holds the components, and each of its
// methods forwards. That is the whole reason the subpackages never import this
// package: the direction is config -> proc -> boot/sweep/process/jail -> root.
//
// The exported surface is unchanged: Config, the sentinel errors and
// JailerExitError are re-exported below, so a caller that named them through
// this package keeps compiling.
package firecracker

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/boot"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/jail"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/process"
	"aiboxd/internal/adapters/outbound/runtime/firecracker/sweep"
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
)

// Config is the adapter's configuration; see the config package.
type Config = config.Config

// The adapter's sentinels, re-exported so a caller keeps one import path.
var (
	// ErrInvalidSpec is wrapped by every rejection of a BootSpec.
	ErrInvalidSpec = config.ErrInvalidSpec
	// ErrInvalidRef is returned for a MachineRef that is not a pid.
	ErrInvalidRef = config.ErrInvalidRef
	// ErrPidFileMissing is returned when the jailer wrote no usable pid file.
	ErrPidFileMissing = config.ErrPidFileMissing
	// ErrMachineNotOurs is returned by Stop for a handle this adapter did not
	// boot.
	ErrMachineNotOurs = process.ErrMachineNotOurs
	// ErrProcessSurvived is returned when the process outlived the stop.
	ErrProcessSurvived = process.ErrProcessSurvived
)

// JailerExitError reports a jailer that exited before its pid file appeared.
type JailerExitError = config.JailerExitError

// Machine is the handle to one booted VM.
type Machine = boot.Machine

// Runtime implements sandbox.Runtime by composing the components.
//
// It owns no logic of its own: each method is a forwarding call to the
// component whose concern it is. Anything that looks like state lives in the
// component that needs it (the Booter's launch bookkeeping), so a Runtime is
// safe to copy in tests and holds nothing that two goroutines would race on.
type Runtime struct {
	cfg     config.Config
	booter  *boot.Booter
	stopper *process.Controller
	sweeper *sweep.Sweeper
	jailer  *jail.Checker
}

// New validates cfg and returns the composed Runtime.
//
// It does not touch the filesystem or the process table: an adapter that fails
// at construction because a directory is missing would make a configuration
// problem look like a boot problem.
func New(cfg Config) (*Runtime, error) {
	valid, err := config.New(cfg)
	if err != nil {
		return nil, err
	}
	booter, err := boot.New(valid)
	if err != nil {
		return nil, err
	}
	return &Runtime{
		cfg:     valid,
		booter:  booter,
		stopper: process.New(valid),
		sweeper: sweep.New(valid),
		jailer:  jail.New(),
	}, nil
}

// Config returns the validated configuration this runtime was built with.
func (r *Runtime) Config() Config { return r.cfg }

// Boot implements ports.Runtime.
func (r *Runtime) Boot(ctx context.Context, spec ports.BootSpec) (ports.Machine, error) {
	return r.booter.Boot(ctx, spec)
}

// Stop implements ports.Runtime.
func (r *Runtime) Stop(ctx context.Context, m ports.Machine) error {
	return r.stopper.Stop(ctx, m)
}

// Diagnose describes a machine's state and what it last wrote.
func (r *Runtime) Diagnose(m ports.Machine) string { return r.stopper.Diagnose(m) }

// CheckConfinement asserts that a jailed VMM really is confined.
func (r *Runtime) CheckConfinement(ref model.MachineRef, sandboxID, hostTree string) error {
	return r.jailer.CheckConfinement(ref, sandboxID, hostTree)
}

// SweepOrphans removes jail directories left by a daemon that died, and kills
// only the VMMs it can prove are still running in them.
func (r *Runtime) SweepOrphans(ctx context.Context, log func(string, ...any)) (swept, killed, kept int, err error) {
	return r.sweeper.SweepOrphans(ctx, log)
}

// The seams the tests drive. Each forwards to the component that owns it, so a
// test in this package can configure the same values the components expose
// without reaching into a private field.
//
// They exist on Runtime because the adapter's public shape is one type: the
// composition is what a caller wires, and a caller that needs to substitute a
// jailer or a chown gets it here rather than by reaching for a subpackage.

// SetJailerEnv replaces the extra environment handed to the jailer.
func (r *Runtime) SetJailerEnv(env []string) { r.booter.SetJailerEnv(env) }

// SetChown replaces the ownership seam for the staged jail.
func (r *Runtime) SetChown(chown func(path string, uid, gid int) error) {
	r.booter.SetChown(chown)
}

// SetJailerPath replaces the jailer binary Boot execs.
func (r *Runtime) SetJailerPath(path string) { r.booter.SetJailerPath(path) }
