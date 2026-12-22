package proc

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"errors"
	"fmt"
	"os"
	"syscall"
)

// RemoveCgroup removes the per-sandbox leaf cgroup directories the jailer
// created, and only those: the shared parent (aiboxd) is never a target. A
// leaf that is already gone is success, so Stop and sweep stay idempotent.
//
// A Config whose Cgroup.Root is empty was not normalized by config.New; it is
// skipped rather than pointed at the host's default hierarchy, so a directly
// constructed Config cannot remove host cgroups by accident. The same applies
// when cgroups are explicitly disabled.
//
// On a real cgroupfs the leaf's interface files cannot be unlinked; rmdir of
// the directory is the removal operation. os.Remove is tried first for that
// reason, falling back to os.RemoveAll only for a plain filesystem fixture
// with regular files in the leaf.
func RemoveCgroup(cfg config.Config, sandboxID string) error {
	if cfg.Cgroup.Disabled || cfg.Cgroup.Root == "" {
		return nil
	}
	paths, err := cfg.CgroupPaths(sandboxID)
	if err != nil {
		return err
	}
	for _, path := range paths {
		if err := removeCgroupDir(path); err != nil {
			return fmt.Errorf("firecracker: remove cgroup %s: %w", path, err)
		}
	}
	return nil
}

func removeCgroupDir(path string) error {
	err := os.Remove(path)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST) {
		err = os.RemoveAll(path)
		if err != nil {
			return err
		}
	} else {
		return err
	}
	if _, statErr := os.Stat(path); statErr == nil {
		return fmt.Errorf("still exists after removal")
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}
	return nil
}
