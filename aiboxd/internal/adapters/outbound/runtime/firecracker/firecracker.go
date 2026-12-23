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
	"os"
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

// SelfCgroupConfig returns the cgroup configuration for this process's cgroup
// v2 delegation: when the daemon runs inside a systemd unit's delegated subtree
// (/system.slice/aiboxd.service), the jailer's parent cgroup is derived from
// /proc/self/cgroup so per-VM leaves are created where the unit can write. On
// hosts without a non-root v2 path it returns the zero config, keeping the
// defaults (/sys/fs/cgroup/aiboxd).
func SelfCgroupConfig() config.CgroupConfig {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return config.CgroupConfig{}
	}
	parent := config.CgroupParentForSelf(string(b))
	if parent == "" {
		return config.CgroupConfig{}
	}
	return config.CgroupConfig{Parent: parent}
}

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
		jailer:  jail.New(valid.RunUID, valid.RunGID),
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

// SetResourceLimit replaces the jailer's --resource-limit value for subsequent
// boots.
func (r *Runtime) SetResourceLimit(limit string) {
	r.cfg.ResourceLimit = limit
	r.booter.SetResourceLimit(limit)
}
