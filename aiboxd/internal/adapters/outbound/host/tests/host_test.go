package tests

import (
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/adapters/outbound/host"
)

// TestRequiredMultipliesByPerVM is the whole arithmetic of the fd prerequisite: one
// sandbox's descriptor budget times the number of sandboxes.
//
// MUTATION: drop the *perVM term (return capacity) -> red at every perVM != 1 case;
// this is the mutation the density model names, and it is why the table carries a
// non-unit perVM at all.
func TestRequiredMultipliesByPerVM(t *testing.T) {
	for _, tc := range []struct {
		capacity, perVM, want uint64
	}{
		{capacity: 0, perVM: 3, want: 0},
		{capacity: 1, perVM: 3, want: 3},
		{capacity: 8, perVM: 3, want: 24},
		{capacity: 1, perVM: 1, want: 1},
		{capacity: 100, perVM: 64, want: 6400},
	} {
		if got := host.Required(tc.capacity, tc.perVM); got != tc.want {
			t.Errorf("Required(%d, %d) = %d, want %d", tc.capacity, tc.perVM, got, tc.want)
		}
	}
}

// TestRequiredIsZeroWhenUnconfigured: with no limit there is nothing to size
// against, so the requirement is 0 and nothing may refuse on it. This is what keeps
// an uncapped daemon from failing startup on an unmeasured host.
//
// MUTATION: return perVM for capacity 0 -> red, and preflight would refuse an
// uncapped daemon.
func TestRequiredIsZeroWhenUnconfigured(t *testing.T) {
	for _, perVM := range []uint64{0, 1, 3, 1000} {
		if got := host.Required(0, perVM); got != 0 {
			t.Errorf("Required(0, %d) = %d, want 0: nothing is sized when no limit is set",
				perVM, got)
		}
	}
}

// TestBindingNamesWhichConstraintBindsFirst pins the ADVISORY computation: given the
// three values, which runs out first, and the capacity it would allow.
//
// It is advisory only — nothing refuses on it — so the test states the ordering
// rather than a verdict.
//
// MUTATION: compare RAM in MiB against fds without converting, or return the first
// constraint unconditionally -> red on the cases where a non-RAM constraint binds.
func TestBindingNamesWhichConstraintBindsFirst(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   host.BindingInput
		want host.Binding
	}{
		{
			name: "RAM binds",
			in:   host.BindingInput{MemoryMiBAvailable: 1024, MemoryMiBPerVM: 256, NoFileHard: 1000000, NoFilePerVM: 3, ARPEntries: 1000000},
			want: host.Binding{Constraint: host.ConstraintMemory, Capacity: 4},
		},
		{
			name: "fds bind",
			in:   host.BindingInput{MemoryMiBAvailable: 100000, MemoryMiBPerVM: 256, NoFileHard: 300, NoFilePerVM: 3, ARPEntries: 1000000},
			want: host.Binding{Constraint: host.ConstraintNoFile, Capacity: 100},
		},
		{
			name: "ARP binds",
			in:   host.BindingInput{MemoryMiBAvailable: 100000, MemoryMiBPerVM: 256, NoFileHard: 1000000, NoFilePerVM: 3, ARPEntries: 306},
			want: host.Binding{Constraint: host.ConstraintARP, Capacity: 102},
		},
		{
			name: "all zero per-VM is unknown",
			in:   host.BindingInput{},
			want: host.Binding{Constraint: host.ConstraintUnknown},
		},
		{
			name: "no memory fact is unknown",
			in:   host.BindingInput{MemoryMiBAvailable: 0, MemoryMiBPerVM: 256, NoFileHard: 900, NoFilePerVM: 3, ARPEntries: 900},
			want: host.Binding{Constraint: host.ConstraintUnknown},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := host.Binds(tc.in)
			if got.Constraint != tc.want.Constraint {
				t.Errorf("Binds().Constraint = %v, want %v", got.Constraint, tc.want.Constraint)
			}
			if tc.want.Constraint != host.ConstraintUnknown && got.Capacity != tc.want.Capacity {
				t.Errorf("Binds().Capacity = %d, want %d", got.Capacity, tc.want.Capacity)
			}
		})
	}
}

// TestBindingIsTheMinimumNotTheFirst: a badly ordered comparison would report RAM
// whenever RAM is present, which is the failure mode a naive implementation has.
// This states it directly.
func TestBindingIsTheMinimumNotTheFirst(t *testing.T) {
	// RAM allows 10, fds allow 2, ARP allows 1000: fds must win.
	got := host.Binds(host.BindingInput{
		MemoryMiBAvailable: 2560, MemoryMiBPerVM: 256,
		NoFileHard: 6, NoFilePerVM: 3,
		ARPEntries: 3000,
	})
	if got.Constraint != host.ConstraintNoFile || got.Capacity != 2 {
		t.Fatalf("Binds = %+v, want {NoFile 2}: the binding constraint is the smallest capacity", got)
	}
}

// TestConstraintStringsAreStable: status prints these, so the wording is a contract.
func TestConstraintStringsAreStable(t *testing.T) {
	for c, want := range map[host.Constraint]string{
		host.ConstraintMemory:  "memory",
		host.ConstraintNoFile:  "file descriptors",
		host.ConstraintARP:     "neighbour table",
		host.ConstraintUnknown: "unknown",
	} {
		if got := c.String(); got != want {
			t.Errorf("Constraint(%d).String() = %q, want %q", int(c), got, want)
		}
	}
}

// stubHost is the whole host surface preflight reads, with every value the test
// sets. No test in this package performs a real syscall or reads a real /proc: the
// injection is what makes the assertions about MESSAGES rather than about this
// runner's kernel.
type stubHost struct {
	hard      uint64
	err       error
	memMiB    uint64
	thresh    host.Thresholds
	threshErr error
	called    []string
}

func (s *stubHost) host() host.Host {
	return host.Host{
		NoFileHard: func() (uint64, error) {
			s.called = append(s.called, "NoFileHard")
			return s.hard, s.err
		},
		MemAvailableMiB: func() (uint64, error) {
			s.called = append(s.called, "MemAvailableMiB")
			return s.memMiB, nil
		},
		NeighbourThresholds: func() (host.Thresholds, error) {
			s.called = append(s.called, "NeighbourThresholds")
			return s.thresh, s.threshErr
		},
	}
}

// TestPreflightRefusesWhenTheHardLimitIsBelowRequired is the ONE error case: a
// prerequisite that cannot be met. The message must name LimitNOFILE= and the
// number, because that is the remedy an operator applies.
//
// MUTATION: Required drops the *perVM term -> the requirement collapses to `capacity`
// (8), the stub's 20 now suffices, and this case goes GREEN: the test reds.
func TestPreflightRefusesWhenTheHardLimitIsBelowRequired(t *testing.T) {
	s := &stubHost{hard: 20, memMiB: 1 << 20, thresh: host.Thresholds{First: 1, Second: 2, Third: 3}}
	cfg := host.Config{Capacity: 8, PerSandboxFds: 3, MemoryMiBPerVM: 256}

	advisories, err := host.Check(s.host(), cfg)
	if err == nil {
		t.Fatalf("Check accepted hard=20 for 8 sandboxes at 3 fds each (needs 24); advisories=%v",
			advisories)
	}
	if !errors.Is(err, host.ErrInsufficientFds) {
		t.Errorf("err = %v, not host.ErrInsufficientFds", err)
	}
	for _, want := range []string{"LimitNOFILE", "24", "20", "ulimit -Hn"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not contain %q, so the remedy is not stated:\n%v", want, err)
		}
	}
}

// TestPreflightIsSatisfiedAtExactlyRequired: the boundary is inclusive. A hard limit
// of exactly the requirement is sufficient — refusing it would be off by one in the
// direction that blocks a correctly sized host.
//
// MUTATION: `<` becomes `<=` in the refusal -> red here.
func TestPreflightIsSatisfiedAtExactlyRequired(t *testing.T) {
	s := &stubHost{hard: 24, memMiB: 1 << 20, thresh: host.Thresholds{First: 1, Second: 2, Third: 3}}
	if _, err := host.Check(s.host(), host.Config{Capacity: 8, PerSandboxFds: 3, MemoryMiBPerVM: 256}); err != nil {
		t.Fatalf("hard=24 for a requirement of 24 refused: %v", err)
	}
}

// TestPreflightNeverRefusesWhenUncapped is the inertness rule at the fd level: with
// capacity 0 there is nothing to size against, so no requirement is computed and
// nothing is refused, whatever the host's limit is.
//
// MUTATION: treat 0 as a capacity -> red, the tiny-stub case refuses.
func TestPreflightNeverRefusesWhenUncapped(t *testing.T) {
	for _, hard := range []uint64{0, 1, 5} {
		s := &stubHost{hard: hard, memMiB: 1024, thresh: host.Thresholds{First: 1, Second: 2, Third: 3}}
		advisories, err := host.Check(s.host(), host.Config{Capacity: 0, PerSandboxFds: 3, MemoryMiBPerVM: 256})
		if err != nil {
			t.Fatalf("uncapped preflight refused on hard=%d: %v", hard, err)
		}
		for _, a := range advisories {
			if a.Kind == host.AdvisoryFds {
				t.Errorf("uncapped preflight emitted an fd requirement: %+v", a)
			}
		}
	}
}

// TestPreflightAdvisoriesNeverRefuse: the ARP shortfall is ADVISORY. A host with a
// tiny neighbour table must still start, with a warning that names the exact
// sysctl line and labels the entry count an estimate.
//
// MUTATION: turn the ARP advisory into an error -> red here ("starts regardless").
func TestPreflightAdvisoriesNeverRefuse(t *testing.T) {
	s := &stubHost{hard: 100000, memMiB: 1 << 20, thresh: host.Thresholds{First: 1, Second: 2, Third: 3}}
	advisories, err := host.Check(s.host(), host.Config{Capacity: 100, PerSandboxFds: 3, MemoryMiBPerVM: 256})
	if err != nil {
		t.Fatalf("a neighbour-table shortfall refused startup: %v", err)
	}
	var arp *host.Advisory
	for i := range advisories {
		if advisories[i].Kind == host.AdvisoryARP {
			arp = &advisories[i]
		}
	}
	if arp == nil {
		t.Fatalf("no ARP advisory for a table of 3 entries and 100 sandboxes: %+v", advisories)
	}
	if !strings.Contains(arp.Message, "estimate") {
		t.Errorf("the ARP advisory does not label its per-sandbox count an estimate:\n%s", arp.Message)
	}
	if !strings.Contains(arp.Message, "sysctl -w net.ipv4.neigh.default.gc_thresh") {
		t.Errorf("the ARP advisory does not give the exact sysctl line:\n%s", arp.Message)
	}
	// The remedy must name all three, since the kernel requires them ordered.
	for _, n := range []string{"gc_thresh1=", "gc_thresh2=", "gc_thresh3="} {
		if !strings.Contains(arp.Message, n) {
			t.Errorf("the ARP advisory omits %s:\n%s", n, arp.Message)
		}
	}
}

// TestPreflightReportsAMissingPrerequisiteRead: when the hard limit cannot be read
// at all, preflight FAILS CLOSED — it cannot prove the prerequisite, so it does not
// claim to have.
//
// MUTATION: ignore the read error and continue with 0 -> red, either it refuses for
// the wrong reason or it passes silently.
func TestPreflightReportsAMissingPrerequisiteRead(t *testing.T) {
	s := &stubHost{err: errors.New("getrlimit: operation not permitted"), thresh: host.Thresholds{First: 1, Second: 2, Third: 3}}
	_, err := host.Check(s.host(), host.Config{Capacity: 4, PerSandboxFds: 3, MemoryMiBPerVM: 256})
	if err == nil {
		t.Fatal("Check ignored an unreadable hard limit and claimed the prerequisite was met")
	}
	if !strings.Contains(err.Error(), "operation not permitted") {
		t.Errorf("the error hides the cause: %v", err)
	}
}

// TestPreflightAdvisoryOnShortMemory: RAM is advisory too. A capacity the host's
// available memory cannot hold is a warning naming the numbers, never a refusal —
// the number is a snapshot and the guest's real footprint is workload-dependent.
func TestPreflightAdvisoryOnShortMemory(t *testing.T) {
	s := &stubHost{hard: 100000, memMiB: 512, thresh: host.Thresholds{First: 1, Second: 2, Third: 3}}
	advisories, err := host.Check(s.host(), host.Config{Capacity: 100, PerSandboxFds: 3, MemoryMiBPerVM: 256})
	if err != nil {
		t.Fatalf("a memory shortfall refused startup: %v", err)
	}
	var found bool
	for _, a := range advisories {
		if a.Kind == host.AdvisoryMemory {
			found = true
			for _, want := range []string{"512", "25600"} {
				if !strings.Contains(a.Message, want) {
					t.Errorf("the memory advisory omits %q:\n%s", want, a.Message)
				}
			}
		}
	}
	if !found {
		t.Fatalf("no memory advisory for 512 MiB available and 100 x 256 MiB: %+v", advisories)
	}
}

// TestAdvisoryReflinkKindAndMessage pins the startup advisory: an unsupported
// reflink filesystem is a warning, not a refusal. It names the directory, the
// full-copy fallback, the supported filesystems and the unsupported ones.
func TestAdvisoryReflinkKindAndMessage(t *testing.T) {
	if got := host.AdvisoryReflink.String(); got != "reflink" {
		t.Errorf("AdvisoryReflink.String() = %q, want %q", got, "reflink")
	}
	dir := "/var/cache/aiboxd"
	cause := errors.New("operation not supported")
	adv := host.ReflinkAdvisory(dir, cause)
	if adv.Kind != host.AdvisoryReflink {
		t.Errorf("ReflinkAdvisory kind = %v, want AdvisoryReflink", adv.Kind)
	}
	msg := adv.Message
	if !strings.Contains(msg, dir) {
		t.Errorf("advisory does not name %q:\n%s", dir, msg)
	}
	for _, want := range []string{"full copies", "reflink=1", "ext4", "overlay", "tmpfs"} {
		if !strings.Contains(msg, want) {
			t.Errorf("advisory does not contain %q:\n%s", want, msg)
		}
	}
	low := strings.ToLower(msg)
	for _, want := range []string{"btrfs", "xfs", "fall back", "operation not supported"} {
		if !strings.Contains(low, want) {
			t.Errorf("advisory does not mention %q:\n%s", want, msg)
		}
	}
}

// TestCheckTouchesNoHostWhenUncapped is the "-backend=fake never probes" rule at
// this layer: an uncapped configuration reads NOTHING, so the fake path cannot fail
// on a host fact.
//
// MUTATION: read all three unconditionally -> red, s.called is non-empty.
func TestCheckTouchesNoHostWhenUncapped(t *testing.T) {
	s := &stubHost{}
	if _, err := host.Check(s.host(), host.Config{Capacity: 0}); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(s.called) != 0 {
		t.Errorf("uncapped Check read the host: %v; there is nothing to size against", s.called)
	}
}
