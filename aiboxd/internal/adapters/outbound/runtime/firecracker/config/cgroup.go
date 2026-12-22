package config

import (
	"aiboxd/internal/domain/sandbox/ports"
	"fmt"
	"path/filepath"
	"strings"
)

// CgroupConfig configures the per-VM cgroup the jailer creates for each VMM.
//
// Per-VM cgroups are ON by default; Disabled is the explicit opt-out. The
// zero value of Version/Parent/Root/PidsMax/CPUPeriodMicros selects the
// defaults below, so a deployment that does not care about cgroup tuning gets
// a working v2 setup under /sys/fs/cgroup/aiboxd/<sandbox-id>.
type CgroupConfig struct {
	// Disabled turns per-VM cgroup creation and cleanup off.
	Disabled bool
	// Version is the cgroup hierarchy version: "2" (default) or "1".
	Version string
	// Parent is the relative cgroup path under the hierarchy root. Default
	// "aiboxd". Must be relative and clean; the per-VM leaf is Parent/<id>.
	Parent string
	// Root is the hierarchy mount point. Default "/sys/fs/cgroup". For v1 it is
	// the base holding the controller mount directories.
	Root string
	// PidsMax is pids.max for each VM. Default 1024.
	PidsMax int
	// CPUPeriodMicros is the cpu.max / cpu.cfs_period_us period in
	// microseconds. Default 100000. Quota is VCPUs * period.
	CPUPeriodMicros int
}

// Cgroup defaults. Exported so docs and callers can name the values without
// duplicating them.
const (
	DefaultCgroupVersion         = "2"
	DefaultCgroupParent          = "aiboxd"
	DefaultCgroupRoot            = "/sys/fs/cgroup"
	DefaultCgroupPidsMax         = 1024
	DefaultCgroupCPUPeriodMicros = 100000
)

// effectiveCgroup fills zero values with defaults without mutating the config,
// so a directly constructed Config behaves like one from New.
func (c Config) effectiveCgroup() CgroupConfig {
	cg := c.Cgroup
	if cg.Version == "" {
		cg.Version = DefaultCgroupVersion
	}
	if cg.Parent == "" {
		cg.Parent = DefaultCgroupParent
	}
	if cg.Root == "" {
		cg.Root = DefaultCgroupRoot
	}
	if cg.PidsMax == 0 {
		cg.PidsMax = DefaultCgroupPidsMax
	}
	if cg.CPUPeriodMicros == 0 {
		cg.CPUPeriodMicros = DefaultCgroupCPUPeriodMicros
	}
	return cg
}

func normalizeCgroup(cfg *Config) error {
	if cfg.Cgroup.Disabled {
		return nil
	}
	cg := cfg.effectiveCgroup()
	if err := validateCgroup(cg); err != nil {
		return err
	}
	cfg.Cgroup = cg
	return nil
}

func validateCgroup(cg CgroupConfig) error {
	if cg.Version != "1" && cg.Version != "2" {
		return fmt.Errorf("%w: cgroup version %q is not 1 or 2", ErrInvalidSpec, cg.Version)
	}
	if cg.Parent == "" || filepath.IsAbs(cg.Parent) || filepath.Clean(cg.Parent) != cg.Parent {
		return fmt.Errorf("%w: cgroup parent %q must be a clean relative path", ErrInvalidSpec, cg.Parent)
	}
	for _, part := range strings.Split(cg.Parent, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("%w: cgroup parent %q escapes the hierarchy root", ErrInvalidSpec, cg.Parent)
		}
	}
	if cg.Root == "" || !filepath.IsAbs(cg.Root) || filepath.Clean(cg.Root) != cg.Root {
		return fmt.Errorf("%w: cgroup root %q must be a clean absolute path", ErrInvalidSpec, cg.Root)
	}
	if cg.PidsMax <= 0 {
		return fmt.Errorf("%w: cgroup pids limit %d must be positive", ErrInvalidSpec, cg.PidsMax)
	}
	if cg.CPUPeriodMicros <= 0 {
		return fmt.Errorf("%w: cgroup cpu period %d must be positive", ErrInvalidSpec, cg.CPUPeriodMicros)
	}
	return nil
}

// CgroupEnabled reports whether per-VM cgroup creation and cleanup are on.
func (c Config) CgroupEnabled() bool { return !c.Cgroup.Disabled }

// CgroupRoot returns the hierarchy root cleanup targets, or "" when cgroups
// are disabled. It is carried on the Machine handle so Stop only cleans up
// leaves for boots that actually enabled cgroups.
func (c Config) CgroupRoot() string {
	if c.Cgroup.Disabled {
		return ""
	}
	return c.effectiveCgroup().Root
}

// CgroupArgs returns the jailer flags that configure the per-VM cgroup for
// spec, in a deterministic order. It returns nil, nil when cgroups are
// disabled. Invalid limits are a hard error, never a zero-valued cgroup file.
func (c Config) CgroupArgs(spec ports.BootSpec) ([]string, error) {
	if c.Cgroup.Disabled {
		return nil, nil
	}
	cg := c.effectiveCgroup()
	if err := validateCgroup(cg); err != nil {
		return nil, err
	}
	if !spec.VCPUs.Valid() {
		return nil, fmt.Errorf("%w: vcpu count %d is invalid for the cgroup cpu limit", ErrInvalidSpec, spec.VCPUs)
	}
	if !spec.MemoryMiB.Valid() {
		return nil, fmt.Errorf("%w: memory %v is invalid for the cgroup memory limit", ErrInvalidSpec, spec.MemoryMiB)
	}
	memBytes := int64(spec.MemoryMiB) * 1024 * 1024
	period := int64(cg.CPUPeriodMicros)
	quota := int64(spec.VCPUs) * period
	args := []string{"--cgroup-version", cg.Version}
	if cg.Version == "1" {
		args = append(args,
			"--cgroup", fmt.Sprintf("memory.limit_in_bytes=%d", memBytes),
			"--cgroup", fmt.Sprintf("cpu.cfs_quota_us=%d", quota),
			"--cgroup", fmt.Sprintf("cpu.cfs_period_us=%d", period),
			"--cgroup", fmt.Sprintf("pids.max=%d", cg.PidsMax),
		)
	} else {
		args = append(args,
			"--cgroup", fmt.Sprintf("memory.max=%d", memBytes),
			"--cgroup", fmt.Sprintf("cpu.max=%d %d", quota, period),
			"--cgroup", fmt.Sprintf("pids.max=%d", cg.PidsMax),
		)
	}
	args = append(args, "--parent-cgroup", cg.Parent)
	return args, nil
}

// CgroupPaths returns the per-sandbox leaf cgroup directories cleanup removes.
// It returns nil, nil when cgroups are disabled and refuses an id that is not
// a single safe path component, so the parent cgroup can never be targeted.
func (c Config) CgroupPaths(sandboxID string) ([]string, error) {
	if c.Cgroup.Disabled {
		return nil, nil
	}
	if sandboxID == "" || sandboxID == "." || sandboxID == ".." || strings.ContainsAny(sandboxID, `/\`) {
		return nil, fmt.Errorf("%w: sandbox id %q is not a usable cgroup directory name", ErrInvalidSpec, sandboxID)
	}
	cg := c.effectiveCgroup()
	if err := validateCgroup(cg); err != nil {
		return nil, err
	}
	if cg.Version == "1" {
		controllers := []string{"memory", "cpu", "cpu,cpuacct", "pids"}
		out := make([]string, 0, len(controllers))
		for _, ctrl := range controllers {
			out = append(out, filepath.Join(cg.Root, ctrl, cg.Parent, sandboxID))
		}
		return out, nil
	}
	return []string{filepath.Join(cg.Root, cg.Parent, sandboxID)}, nil
}
