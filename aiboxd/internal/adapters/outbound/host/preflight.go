package host

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// ErrInsufficientFds is the ONE refusal this package issues: the process's hard
// descriptor limit cannot hold the configured sandboxes.
//
// It is a distinct sentinel so the caller can tell a prerequisite refusal (fail
// startup) from everything else (print and continue), rather than matching wording.
var ErrInsufficientFds = errors.New("host cannot hold the configured sandboxes")

// Host is the three reads preflight performs, as functions so a test substitutes
// them and no test in this package performs a real syscall or reads a real /proc.
type Host struct {
	// NoFileHard returns RLIMIT_NOFILE's hard limit for this process.
	NoFileHard func() (uint64, error)
	// MemAvailableMiB returns MemAvailable from /proc/meminfo, in MiB.
	MemAvailableMiB func() (uint64, error)
	// NeighbourThresholds returns gc_thresh1..3.
	NeighbourThresholds func() (Thresholds, error)
}

// System returns the Host that reads the real machine.
//
// It is the ONLY constructor that touches the host, and the caller uses it on the
// real-backend path only: -backend=fake resolves its fds against nothing.
func System() Host {
	return Host{
		NoFileHard:      noFileHardLimit,
		MemAvailableMiB: memAvailableMiB,
		NeighbourThresholds: func() (Thresholds, error) {
			return NeighbourThresholds("/")
		},
	}
}

// NoFileHardLimit is the hard RLIMIT_NOFILE: Max, not Cur.
//
// The distinction is the whole point of the check. Cur is what this process may
// hold now; Max is what it could raise itself to without privilege. aiboxd does NOT
// call Setrlimit — a daemon that silently raised its own limit would be changing a
// systemd unit's policy from inside the program — so the number that matters is the
// one the unit (LimitNOFILE=) granted.
//
// It is EXPORTED so the composition root can size the jailer's budget from the same
// fact preflight checks, without a second Getrlimit call that could disagree.
func NoFileHardLimit() (uint64, error) {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		return 0, err
	}
	return lim.Max, nil
}

// noFileHardLimit is the unexported name the Host seam binds.
func noFileHardLimit() (uint64, error) { return NoFileHardLimit() }

// MemAvailableMiB reads MemAvailable from /proc/meminfo, in MiB.
func MemAvailableMiB() (uint64, error) { return memAvailableMiB() }

// memAvailableMiB reads MemAvailable from /proc/meminfo.
//
// MemAvailable and not MemFree: MemFree excludes reclaimable page cache, so it
// would understate what a new guest can use by the whole cache.
func memAvailableMiB() (uint64, error) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		rest, ok := strings.CutPrefix(line, "MemAvailable:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return 0, fmt.Errorf("host: MemAvailable is empty")
		}
		kb, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("host: MemAvailable is not an integer (%q): %w", fields[0], err)
		}
		return kb / 1024, nil
	}
	return 0, fmt.Errorf("host: /proc/meminfo has no MemAvailable line")
}

// AdvisoryKind separates the warnings so a caller can label them.
type AdvisoryKind int

const (
	// AdvisoryFds is a descriptor shortfall the hard limit CAN meet but the
	// configured ceiling will not reach. It never refuses.
	AdvisoryFds AdvisoryKind = iota
	// AdvisoryMemory is a memory shortfall.
	AdvisoryMemory
	// AdvisoryARP is a neighbour-table shortfall.
	AdvisoryARP
	// AdvisoryReflink is a cache dir whose filesystem cannot reflink; per-sandbox
	// disks fall back to full copies.
	AdvisoryReflink
)

func (k AdvisoryKind) String() string {
	switch k {
	case AdvisoryFds:
		return "fds"
	case AdvisoryMemory:
		return "memory"
	case AdvisoryARP:
		return "neighbour-table"
	case AdvisoryReflink:
		return "reflink"
	}
	return "advisory"
}

// Advisory is one warning, as text an operator can act on.
type Advisory struct {
	Kind    AdvisoryKind
	Message string
}

// ReflinkAdvisory formats the advisory for a cache dir whose filesystem cannot
// reflink. Cloning still works by falling back to full copies, so this never
// refuses startup; it names the directory, the fallback and the filesystems
// that do support reflink.
func ReflinkAdvisory(dir string, cause error) Advisory {
	return Advisory{
		Kind: AdvisoryReflink,
		Message: fmt.Sprintf(
			"cache dir %s is not on a reflink-capable filesystem (%v); per-sandbox "+
				"disks will fall back to full copies. Put -cache-dir on Btrfs, or on "+
				"XFS with reflink=1; ext4, overlayfs and tmpfs do not support reflink",
			dir, cause),
	}
}

// Config is what preflight needs from the operator's settings.
type Config struct {
	// Capacity is -max-sandboxes. 0 is uncapped: nothing is sized, nothing is read
	// and nothing is refused.
	Capacity domainCapacity
	// PerSandboxFds is the descriptor budget one sandbox needs.
	PerSandboxFds uint64
	// MemoryMiBPerVM is the guest memory per sandbox, used by the memory advisory.
	MemoryMiBPerVM uint64
}

// domainCapacity is uint64-shaped so this package needs no import of the domain:
// the caller converts from domain.MaxSandboxes once.
type domainCapacity = uint64

// Check runs the prerequisite and the advisories.
//
// It returns an ERROR only when a prerequisite cannot be met: the hard descriptor
// limit is below Required(capacity, PerSandboxFds). Everything else is an Advisory.
//
// An UNCAPPED configuration (capacity 0) returns immediately WITHOUT reading the
// host. That is what makes the fake backend's path provably free of host reads and
// what stops an unconfigured daemon failing on a number nothing asked it to check.
//
// A read that FAILS is an error, not a zero: a prerequisite that cannot be verified
// must not be reported as satisfied, and a memory or table figure that could not be
// read must not be presented as a measurement.
func Check(h Host, cfg Config) ([]Advisory, error) {
	if cfg.Capacity == 0 {
		return nil, nil
	}

	hard, err := h.NoFileHard()
	if err != nil {
		return nil, fmt.Errorf("check the descriptor limit: %w", err)
	}
	required := Required(cfg.Capacity, cfg.PerSandboxFds)
	if hard < required {
		return nil, fmt.Errorf("%w: %d sandboxes at %d descriptors each need %d, but this "+
			"process's hard RLIMIT_NOFILE is %d. Raise it for the service "+
			"(LimitNOFILE=%d in a systemd unit), raise the shell's hard limit with "+
			"`ulimit -Hn %d`, or lower -max-sandboxes",
			ErrInsufficientFds, cfg.Capacity, cfg.PerSandboxFds, required, hard, required, required)
	}

	var out []Advisory

	// Memory: advisory, because MemAvailable is a snapshot and a guest's real
	// footprint depends on its workload.
	if cfg.MemoryMiBPerVM > 0 {
		avail, err := h.MemAvailableMiB()
		if err != nil {
			return nil, fmt.Errorf("check available memory: %w", err)
		}
		need := cfg.Capacity * cfg.MemoryMiBPerVM
		if avail < need {
			out = append(out, Advisory{Kind: AdvisoryMemory, Message: fmt.Sprintf(
				"-max-sandboxes=%d at %d MiB per guest needs %d MiB; %d MiB is available "+
					"(MemAvailable). Guests will page or fail to start under that load",
				cfg.Capacity, cfg.MemoryMiBPerVM, need, avail)})
		}
	}

	// Neighbour table: advisory, and the estimate is labelled as one.
	thresh, err := h.NeighbourThresholds()
	if err != nil {
		return nil, fmt.Errorf("check the neighbour table: %w", err)
	}
	needARP := cfg.Capacity * EstimatedARPEntriesPerSandbox
	if thresh.Third < needARP {
		rec := Recommends(cfg.Capacity, EstimatedARPEntriesPerSandbox)
		out = append(out, Advisory{Kind: AdvisoryARP, Message: fmt.Sprintf(
			"-max-sandboxes=%d needs about %d neighbour-table entries at an estimate of %d "+
				"per sandbox (an estimate, not a measurement); gc_thresh3 is %d and the "+
				"current set is %d/%d/%d. To raise it: %s",
			cfg.Capacity, needARP, EstimatedARPEntriesPerSandbox, thresh.Third,
			thresh.First, thresh.Second, thresh.Third, arpSysctlLine(rec))})
	}

	return out, nil
}
