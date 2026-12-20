package preflight

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/outbound/host"
)

// startupPreflight is the daemon's startup check, in one place so both its rules are
// assertable without a host and without serving.
//
// # Only the real backend
//
// -backend=fake returns immediately and the Host is never consulted: the doubles
// need no descriptors, no memory and no neighbour entries, and a fake run that read
// /proc would fail on an unrelated host fact for a backend that uses none of it.
//
// # Uncapped reads nothing
//
// capacity 0 means no limit was configured, so there is nothing to size against.
// host.Check returns early for it and so does the jailer cross-check: this is what
// keeps the change inert until an operator states a number.
//
// # One refusal, the rest reported
//
// A descriptor limit that cannot hold the configured sandboxes FAILS startup. Memory
// and the neighbour table are returned as advisories for the caller to print: both
// are snapshots of workload-dependent quantities, and refusing on them would block a
// host that works.
func Preflight(backend string, capacity uint64, memMiBPerVM uint64, h host.Host) ([]host.Advisory, error) {
	if backend != options.BackendReal {
		return nil, nil
	}
	if capacity == 0 {
		return nil, nil
	}
	return host.Check(h, host.Config{
		Capacity:       capacity,
		PerSandboxFds:  host.EstimatedFdsPerSandbox,
		MemoryMiBPerVM: memMiBPerVM,
	})
}
