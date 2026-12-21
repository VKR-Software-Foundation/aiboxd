package config

import (
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"errors"
	"fmt"
)

// ErrInvalidSpec is wrapped by every rejection of a BootSpec that would
// otherwise produce a VM the demo did not prove.
var ErrInvalidSpec = errors.New("firecracker: invalid boot spec")

// ErrInvalidRef is returned by Stop for a MachineRef that is not a pid, and by
// CheckConfinement for the same reason.
var ErrInvalidRef = errors.New("firecracker: machine ref is not a pid")

// ErrProcessSurvived is returned when the process is still alive after the kill
// grace period. The jail tree is deliberately NOT removed in that case: the
// running VMM still has its rootfs open, and the directory is exactly the
// evidence needed to diagnose why it would not die.
var ErrProcessSurvived = errors.New("firecracker: machine process survived the stop")

// Validate rejects a spec before anything is created, so a bad request cannot
// leave a half-staged jail or a running VM behind.
func Validate(spec ports.BootSpec) error {
	if err := validateSandboxID(spec.SandboxID); err != nil {
		return err
	}
	if !spec.VCPUs.Valid() {
		return fmt.Errorf("%w: vcpu count %d is invalid", ErrInvalidSpec, spec.VCPUs)
	}
	if !spec.MemoryMiB.Valid() {
		return fmt.Errorf("%w: memory %v is invalid", ErrInvalidSpec, spec.MemoryMiB)
	}
	if spec.KernelPath == "" {
		return fmt.Errorf("%w: no kernel path", ErrInvalidSpec)
	}
	if spec.RootFSPath == "" {
		return fmt.Errorf("%w: no rootfs path", ErrInvalidSpec)
	}
	if spec.WritablePath != "" && spec.WritablePath == spec.RootFSPath {
		// vdb is opened read-write and the rootfs is a shared image; pointing
		// the writable drive at it would let one sandbox write into every
		// sandbox's image.
		return fmt.Errorf("%w: writable path is the root filesystem %q", ErrInvalidSpec, spec.WritablePath)
	}
	// The TAP name and MAC are written into the VMM config verbatim, so an
	// empty one is a VM that boots without a working NIC.
	if spec.Network.TAP() == "" {
		return fmt.Errorf("%w: network attachment has no TAP device", ErrInvalidSpec)
	}
	// The guest address and prefix are what UpdateInterface must repeat, and a
	// config without a NIC cannot serve any of them, so they are validated with
	// the fields that reach the VMM config.
	if spec.Network.IP() == "" {
		return fmt.Errorf("%w: network attachment has no guest IP", ErrInvalidSpec)
	}
	if spec.Network.MAC() == "" {
		return fmt.Errorf("%w: network attachment has no MAC", ErrInvalidSpec)
	}
	if spec.Network.NetworkID() == "" {
		return fmt.Errorf("%w: network attachment has no network namespace id", ErrInvalidSpec)
	}
	// The console names are jail-relative file names, never host paths: the
	// adapter chooses the base of each one (see ConsoleLogPaths and
	// consoleLogNames). An empty list is legal and means the adapter's own two.
	for _, name := range spec.ConsoleLogPaths {
		if err := ValidateConsoleLogName(name); err != nil {
			return err
		}
	}
	return nil
}

// validateSandboxID keeps the id usable as one path component in the jail
// layout and as the jailer's --id.
//
// The ALPHABET is not restated here: it is sandbox.ValidateSandboxID, the single
// source of truth (domain.SandboxIDCharset, derived from the jailer's rule). A
// second copy in this file is precisely how the original defect happened — the
// copy said [A-Za-z0-9._-], the jailer said [A-Za-z0-9.-], and an id the API
// accepted ("alpine_3.20") reached the jailer and made it exit 1. What IS
// adapter-specific is the path rule below: "." and ".." pass the alphabet and
// would escape the per-sandbox directory.
func validateSandboxID(id string) error {
	if id == "" {
		return fmt.Errorf("%w: empty sandbox id", ErrInvalidSpec)
	}
	if id == "." || id == ".." {
		return fmt.Errorf("%w: sandbox id %q is not a usable directory name", ErrInvalidSpec, id)
	}
	if err := model.ValidateSandboxID(id); err != nil {
		return fmt.Errorf("%w: sandbox id %q: %s", ErrInvalidSpec, id, err)
	}
	return nil
}

// ValidateSandboxID is validateSandboxID for a component that needs the id rule
// without booting anything (the jail's confinement check).
func ValidateSandboxID(id string) error { return validateSandboxID(id) }
