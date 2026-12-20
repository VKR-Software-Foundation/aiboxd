package tests

import (
	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host"
)

// fakeHost returns a host.Host whose three reads are the given values, so no test
// here performs a real syscall or reads a real /proc.
func fakeHost(hard uint64, memMiB uint64, thresh host.Thresholds) host.Host {
	return host.Host{
		NoFileHard:          func() (uint64, error) { return hard, nil },
		MemAvailableMiB:     func() (uint64, error) { return memMiB, nil },
		NeighbourThresholds: func() (host.Thresholds, error) { return thresh, nil },
	}
}

// TestPreflightRunsOnlyForTheRealBackend is the "-backend=fake never probes" rule:
// the fake path returns immediately and the host is never consulted. A fake run that
// read /proc would fail on a host with an odd limit for a backend that needs nothing.
//
// MUTATION: run preflight for fake too -> the fake subtest reds, because the stub
// records the call.
func TestPreflightRunsOnlyForTheRealBackend(t *testing.T) {
	calls := 0
	h := host.Host{
		NoFileHard:          func() (uint64, error) { calls++; return 1, nil },
		MemAvailableMiB:     func() (uint64, error) { calls++; return 1, nil },
		NeighbourThresholds: func() (host.Thresholds, error) { calls++; return host.Thresholds{}, nil },
	}

	if _, err := backend.Preflight(options.BackendFake, 64, 256, h); err != nil {
		t.Fatalf("fake backend preflight: %v", err)
	}
	if calls != 0 {
		t.Fatalf("-backend=fake read the host %d times; it needs nothing from the machine", calls)
	}
}

// TestPreflightRefusesTheRealBackendWithTooFewDescriptors names the remedy in the
// message an operator sees at startup.
func TestPreflightRefusesTheRealBackendWithTooFewDescriptors(t *testing.T) {
	_, err := backend.Preflight(options.BackendReal, 8, 256, fakeHost(20, 1<<20, host.Thresholds{First: 1, Second: 2, Third: 3}))
	if err == nil {
		t.Fatal("real backend started with a hard limit of 20 for 8 x 3 descriptors")
	}
	for _, want := range []string{"LimitNOFILE", "24", "20"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the startup refusal does not contain %q:\n%v", want, err)
		}
	}
}

// TestPreflightIsInertWhenUncapped: capacity 0 reads nothing and refuses nothing, on
// the real backend too.
func TestPreflightIsInertWhenUncapped(t *testing.T) {
	calls := 0
	h := host.Host{
		NoFileHard:          func() (uint64, error) { calls++; return 0, errors.New("nope") },
		MemAvailableMiB:     func() (uint64, error) { calls++; return 0, nil },
		NeighbourThresholds: func() (host.Thresholds, error) { calls++; return host.Thresholds{}, nil },
	}
	if _, err := backend.Preflight(options.BackendReal, 0, 256, h); err != nil {
		t.Fatalf("uncapped real backend refused: %v", err)
	}
	if calls != 0 {
		t.Fatalf("uncapped preflight read the host %d times", calls)
	}
}

// TestStartupPreflightReturnsAdvisories: a neighbour-table or memory shortfall is
// REPORTED, never fatal — the real backend still starts.
//
// MUTATION: turn an advisory into an error at this seam -> red.
func TestStartupPreflightReturnsAdvisories(t *testing.T) {
	adv, err := backend.Preflight(options.BackendReal, 100, 256, fakeHost(1<<20, 512, host.Thresholds{First: 1, Second: 2, Third: 3}))
	if err != nil {
		t.Fatalf("advisories refused startup: %v", err)
	}
	if len(adv) < 2 {
		t.Fatalf("got %d advisories, want the memory and neighbour-table ones: %+v", len(adv), adv)
	}
}

// TestJailerCrossCheckRunsAtStartup: a -vmm-no-file above the host's hard limit
// fails startup naming both numbers and both flags.
func TestJailerCrossCheckRunsAtStartup(t *testing.T) {
	err := options.CheckJailerNoFile(9000, 4096, "-vmm-no-file", "-vmm-no-file-ceiling")
	if err == nil {
		t.Fatal("a jailer limit above the hard limit was accepted")
	}
	for _, want := range []string{"9000", "4096", "-vmm-no-file"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not contain %q: %v", want, err)
		}
	}
}
