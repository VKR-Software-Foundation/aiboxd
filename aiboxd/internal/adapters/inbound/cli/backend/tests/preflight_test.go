package tests

import (
	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
	"errors"
	"strings"
	"syscall"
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

func reflinkOK(string) error { return nil }

// TestPreflightRunsOnlyForTheRealBackend is the "-backend=fake never probes" rule:
// the fake path returns immediately and neither the host nor the reflink probe is
// consulted. A fake run that read /proc or wrote a probe file would fail on a host
// for a backend that needs nothing from it.
//
// MUTATION: run preflight for fake too -> the fake subtest reds, because the stub
// records the call.
func TestPreflightRunsOnlyForTheRealBackend(t *testing.T) {
	calls := 0
	probeCalls := 0
	h := host.Host{
		NoFileHard:          func() (uint64, error) { calls++; return 1, nil },
		MemAvailableMiB:     func() (uint64, error) { calls++; return 1, nil },
		NeighbourThresholds: func() (host.Thresholds, error) { calls++; return host.Thresholds{}, nil },
	}

	_, err := backend.Preflight(backend.PreflightOptions{
		Backend:      options.BackendFake,
		Capacity:     64,
		MemMiBPerVM:  256,
		CacheDir:     "/var/cache/aiboxd",
		Host:         h,
		ReflinkProbe: func(string) error { probeCalls++; return nil },
		KernelPath:   "/does/not/exist/kernel",
		Arch:         "riscv64",
	})
	if err != nil {
		t.Fatalf("fake backend preflight: %v", err)
	}
	if calls != 0 {
		t.Fatalf("-backend=fake read the host %d times; it needs nothing from the machine", calls)
	}
	if probeCalls != 0 {
		t.Fatalf("-backend=fake ran the reflink probe %d times; it needs nothing from the cache dir", probeCalls)
	}
}

// TestPreflightRefusesTheRealBackendWithTooFewDescriptors names the remedy in the
// message an operator sees at startup.
func TestPreflightRefusesTheRealBackendWithTooFewDescriptors(t *testing.T) {
	_, err := backend.Preflight(backend.PreflightOptions{
		Backend:      options.BackendReal,
		Capacity:     8,
		MemMiBPerVM:  256,
		CacheDir:     "/var/cache/aiboxd",
		Host:         fakeHost(20, 1<<20, host.Thresholds{First: 1, Second: 2, Third: 3}),
		ReflinkProbe: reflinkOK,
		KernelPath:   amd64KernelPath(t),
		Arch:         "amd64",
	})
	if err == nil {
		t.Fatal("real backend started with a hard limit of 20 for 8 x 3 descriptors")
	}
	for _, want := range []string{"LimitNOFILE", "24", "20"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the startup refusal does not contain %q:\n%v", want, err)
		}
	}
}

// TestPreflightUncappedSkipsCapacityReadsButChecksReflink: capacity 0 makes the
// capacity sizing inert (none of the three host reads is consulted), but the
// reflink probe still runs because every sandbox clones its writable disk
// regardless of -max-sandboxes.
func TestPreflightUncappedSkipsCapacityReadsButChecksReflink(t *testing.T) {
	calls := 0
	h := host.Host{
		NoFileHard:          func() (uint64, error) { calls++; return 0, errors.New("nope") },
		MemAvailableMiB:     func() (uint64, error) { calls++; return 0, nil },
		NeighbourThresholds: func() (host.Thresholds, error) { calls++; return host.Thresholds{}, nil },
	}
	var probeDir string
	_, err := backend.Preflight(backend.PreflightOptions{
		Backend:     options.BackendReal,
		Capacity:    0,
		MemMiBPerVM: 256,
		CacheDir:    "/var/cache/aiboxd",
		Host:        h,
		KernelPath:  amd64KernelPath(t),
		Arch:        "amd64",
		ReflinkProbe: func(dir string) error {
			probeDir = dir
			return nil
		},
	})
	if err != nil {
		t.Fatalf("uncapped real backend refused: %v", err)
	}
	if calls != 0 {
		t.Fatalf("uncapped preflight read the capacity host facts %d times", calls)
	}
	if probeDir != "/var/cache/aiboxd" {
		t.Fatalf("reflink probe dir = %q, want the configured cache dir", probeDir)
	}
}

// TestStartupPreflightReturnsAdvisories: a neighbour-table or memory shortfall is
// REPORTED, never fatal — the real backend still starts.
//
// MUTATION: turn an advisory into an error at this seam -> red.
func TestStartupPreflightReturnsAdvisories(t *testing.T) {
	adv, err := backend.Preflight(backend.PreflightOptions{
		Backend:      options.BackendReal,
		Capacity:     100,
		MemMiBPerVM:  256,
		CacheDir:     "/var/cache/aiboxd",
		Host:         fakeHost(1<<20, 512, host.Thresholds{First: 1, Second: 2, Third: 3}),
		ReflinkProbe: reflinkOK,
		KernelPath:   amd64KernelPath(t),
		Arch:         "amd64",
	})
	if err != nil {
		t.Fatalf("advisories refused startup: %v", err)
	}
	if len(adv) < 2 {
		t.Fatalf("got %d advisories, want the memory and neighbour-table ones: %+v", len(adv), adv)
	}
}

// TestStartupPreflightAdvisoryOnUnsupportedReflink: an unsupported filesystem
// does not refuse startup; it appends a reflink advisory naming the cache dir,
// the full-copy fallback, Btrfs/XFS with reflink=1 and the unsupported
// filesystems. The probe runs even when capacity is uncapped, because reflink
// is needed for every sandbox.
//
// MUTATION: skip the probe when capacity == 0 -> red here.
func TestStartupPreflightAdvisoryOnUnsupportedReflink(t *testing.T) {
	cacheDir := "/var/cache/aiboxd"
	var probeDir string
	adv, err := backend.Preflight(backend.PreflightOptions{
		Backend:     options.BackendReal,
		Capacity:    0,
		MemMiBPerVM: 256,
		CacheDir:    cacheDir,
		Host:        fakeHost(1<<20, 1<<20, host.Thresholds{First: 1, Second: 2, Third: 3}),
		KernelPath:  amd64KernelPath(t),
		Arch:        "amd64",
		ReflinkProbe: func(dir string) error {
			probeDir = dir
			return host.ReflinkUnsupportedError(dir, syscall.EOPNOTSUPP)
		},
	})
	if err != nil {
		t.Fatalf("unsupported reflink refused startup: %v", err)
	}
	if probeDir != cacheDir {
		t.Errorf("probe dir = %q, want %q", probeDir, cacheDir)
	}
	var found bool
	for _, a := range adv {
		if a.Kind != host.AdvisoryReflink {
			continue
		}
		found = true
		msg := a.Message
		for _, want := range []string{cacheDir, "full copies", "reflink=1", "ext4", "overlay", "tmpfs"} {
			if !strings.Contains(msg, want) {
				t.Errorf("reflink advisory does not contain %q:\n%s", want, msg)
			}
		}
		low := strings.ToLower(msg)
		for _, want := range []string{"btrfs", "xfs", "fall back"} {
			if !strings.Contains(low, want) {
				t.Errorf("reflink advisory does not mention %q:\n%s", want, msg)
			}
		}
	}
	if !found {
		t.Fatalf("no reflink advisory for an unsupported filesystem: %+v", adv)
	}
}

// TestStartupPreflightPassesOnSupportedReflink: a successful probe lets startup
// proceed with the configured cache dir.
func TestStartupPreflightPassesOnSupportedReflink(t *testing.T) {
	cacheDir := "/var/cache/aiboxd"
	var probeDir string
	_, err := backend.Preflight(backend.PreflightOptions{
		Backend:     options.BackendReal,
		Capacity:    8,
		MemMiBPerVM: 256,
		CacheDir:    cacheDir,
		Host:        fakeHost(1<<20, 1<<20, host.Thresholds{First: 1, Second: 2, Third: 3}),
		KernelPath:  amd64KernelPath(t),
		Arch:        "amd64",
		ReflinkProbe: func(dir string) error {
			probeDir = dir
			return nil
		},
	})
	if err != nil {
		t.Fatalf("supported reflink refused startup: %v", err)
	}
	if probeDir != cacheDir {
		t.Errorf("probe dir = %q, want %q", probeDir, cacheDir)
	}
}

// TestStartupPreflightRejectsAnEmptyCacheDir: the probe must never fall back to
// probing the process temp dir when -cache-dir is unset.
func TestStartupPreflightRejectsAnEmptyCacheDir(t *testing.T) {
	probeCalled := false
	_, err := backend.Preflight(backend.PreflightOptions{
		Backend:     options.BackendReal,
		Capacity:    0,
		MemMiBPerVM: 256,
		CacheDir:    "",
		Host:        fakeHost(1<<20, 1<<20, host.Thresholds{First: 1, Second: 2, Third: 3}),
		KernelPath:  amd64KernelPath(t),
		Arch:        "amd64",
		ReflinkProbe: func(string) error {
			probeCalled = true
			return nil
		},
	})
	if err == nil {
		t.Fatal("startup accepted an empty cache dir")
	}
	if probeCalled {
		t.Error("the probe ran for an empty cache dir; it must not probe a default or temp path")
	}
	if errors.Is(err, host.ErrReflinkUnsupported) {
		t.Fatalf("an empty cache dir was reported as unsupported reflink: %v", err)
	}
	if !strings.Contains(err.Error(), "cache-dir") {
		t.Errorf("the refusal does not name -cache-dir: %v", err)
	}
}

// TestStartupPreflightReportsProbeIOErrorDistinctFromUnsupported: a read-only or
// unwritable cache dir is an I/O error, not a "move to btrfs" refusal.
func TestStartupPreflightReportsProbeIOErrorDistinctFromUnsupported(t *testing.T) {
	cacheDir := "/var/cache/aiboxd"
	_, err := backend.Preflight(backend.PreflightOptions{
		Backend:     options.BackendReal,
		Capacity:    0,
		MemMiBPerVM: 256,
		CacheDir:    cacheDir,
		Host:        fakeHost(1<<20, 1<<20, host.Thresholds{First: 1, Second: 2, Third: 3}),
		KernelPath:  amd64KernelPath(t),
		Arch:        "amd64",
		ReflinkProbe: func(dir string) error {
			return errors.New("cache dir " + dir + ": read-only file system")
		},
	})
	if err == nil {
		t.Fatal("startup accepted a cache dir that failed the probe with an I/O error")
	}
	if errors.Is(err, host.ErrReflinkUnsupported) {
		t.Fatalf("an I/O probe error was misclassified as unsupported reflink: %v", err)
	}
	for _, want := range []string{cacheDir, "read-only file system"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the startup refusal does not contain %q: %v", want, err)
		}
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
