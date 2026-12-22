package preflight

import (
	"errors"
	"fmt"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/outbound/host"
)

// Options is the daemon's startup preflight input. The probe is a field so a
// test can inject a deterministic outcome; nil means host.ProbeReflink.
type Options struct {
	Backend     string
	Capacity    uint64
	MemMiBPerVM uint64
	// CacheDir is the configured artifact cache (-cache-dir). The reflink
	// probe runs against this exact directory.
	CacheDir string
	Host     host.Host
	// KernelPath is the guest kernel (-kernel). The real backend checks its
	// format against the host architecture before anything boots.
	KernelPath string
	// Arch overrides runtime.GOARCH for the architecture checks; empty means
	// the running host's architecture.
	Arch string
	// ReflinkProbe verifies CacheDir's filesystem supports reflink.
	ReflinkProbe func(dir string) error
}

// Preflight is the daemon's startup check, in one place so its rules are
// assertable without a host and without serving.
//
// # Only the real backend
//
// -backend=fake returns immediately and the Host is never consulted: the doubles
// need no descriptors, no memory and no neighbour entries, and a fake run that read
// /proc would fail on an unrelated host fact for a backend that uses none of it.
//
// # Uncapped reads no capacity facts
//
// capacity 0 means no capacity limit was configured, so there is nothing to size
// against. host.Check returns early for it. The reflink probe is NOT capacity
// dependent: every sandbox clones its writable disk, so it runs regardless.
//
// # Refusals, the rest reported
//
// A descriptor limit that cannot hold the configured sandboxes FAILS startup, as
// does a reflink probe that fails for a reason other than unsupported reflink
// (for example an unwritable cache dir). An unsupported-reflink filesystem is an
// advisory: the cloner falls back to full copies, so refusing startup would block
// a host that works. Memory and the neighbour table are returned as advisories
// for the caller to print: both are snapshots of workload-dependent quantities,
// and refusing on them would block a host that works.
func Preflight(o Options) ([]host.Advisory, error) {
	if o.Backend != options.BackendReal {
		return nil, nil
	}
	arch := resolveArch(o.Arch)
	if err := checkSupportedArch(arch); err != nil {
		return nil, err
	}
	advisories, err := host.Check(o.Host, host.Config{
		Capacity:       o.Capacity,
		PerSandboxFds:  host.EstimatedFdsPerSandbox,
		MemoryMiBPerVM: o.MemMiBPerVM,
	})
	if err != nil {
		return nil, err
	}
	if o.CacheDir == "" {
		return nil, errors.New("startup preflight: -cache-dir is required for the real backend")
	}
	if o.KernelPath == "" {
		return nil, errors.New("startup preflight: -kernel is required for the real backend")
	}
	if err := validateKernel(o.KernelPath, arch); err != nil {
		return nil, err
	}
	probe := o.ReflinkProbe
	if probe == nil {
		probe = host.ProbeReflink
	}
	if err := probe(o.CacheDir); err != nil {
		if errors.Is(err, host.ErrReflinkUnsupported) {
			advisories = append(advisories, host.ReflinkAdvisory(o.CacheDir, err))
		} else {
			return nil, fmt.Errorf("startup preflight: %w", err)
		}
	}
	return advisories, nil
}
