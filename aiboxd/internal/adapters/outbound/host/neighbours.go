package host

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The sysctl names this package READS and never writes.
const (
	neighDefault = "net/ipv4/neigh/default"
	procSysRoot  = "/proc/sys"
)

// EstimatedARPEntriesPerSandbox is how many neighbour-table entries one sandbox is
// assumed to occupy.
//
// IT IS AN ESTIMATE, not a measurement, and every message built from it says so. The
// operator declined to boot a sandbox and count the entries: the number is the
// single veth peer plus the default gateway a TAP-only guest resolves through, and
// the real value depends on what the workload talks to.
const EstimatedARPEntriesPerSandbox = 3

// EstimatedFdsPerSandbox is how many descriptors the DAEMON's own limit must be able
// to spare per sandbox.
//
// It is a FLOOR, not an accounting: the check exists to catch a hard limit far too
// small for the configured count, and an underestimate makes it lenient rather than
// wrong. It is fixed at 3.
const EstimatedFdsPerSandbox = 3

// Thresholds is the kernel's three gc_thresh values, in their kernel order.
//
// The ordering is a kernel requirement (gc_thresh1 < gc_thresh2 < gc_thresh3), which
// is why they are a struct rather than a slice: a caller cannot accidentally build a
// valid-looking recommendation out of order.
type Thresholds struct {
	First  uint64
	Second uint64
	Third  uint64
}

// ThreshName returns the sysctl name for the nth neighbour-table threshold.
func ThreshName(n int) string { return "gc_thresh" + strconv.Itoa(n) }

// NeighbourThresholds reads gc_thresh1..3 under root.
//
// root is the filesystem root to read FROM — "/" in production, a t.TempDir() in a
// test. It is a parameter, not a package variable, so a test cannot leave the
// process reading a fixture and so the read is provably against a path the caller
// chose.
//
// It uses os.ReadFile rather than a sysctl interface on purpose: this is a
// read-only advisory, and adding a dependency (or opening /proc/sys for writing)
// would be more capability than the question needs.
func NeighbourThresholds(root string) (Thresholds, error) {
	var out Thresholds
	for n, dst := range map[int]*uint64{1: &out.First, 2: &out.Second, 3: &out.Third} {
		path := filepath.Join(root, procSysRoot, neighDefault, ThreshName(n))
		b, err := os.ReadFile(path)
		if err != nil {
			return Thresholds{}, fmt.Errorf("host: read %s: %w", path, err)
		}
		v, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
		if err != nil {
			return Thresholds{}, fmt.Errorf("host: %s is not an integer (%q): %w", path, string(b), err)
		}
		*dst = v
	}
	return out, nil
}

// Recommends is the gc_thresh set that would hold capacity sandboxes at perVM
// entries each, keeping the kernel's required ordering.
//
// The values are a SUGGESTION printed in an advisory; nothing calls sysctl with
// them. The factors (2 and 4) are the kernel's own relationship between the three
// thresholds, scaled so the third is the entry total the capacity implies.
func Recommends(capacity uint64, perVM uint64) Thresholds {
	total := capacity * perVM
	third := total + total/4 // headroom: the table also holds the host's own entries
	second := third / 2
	first := second / 2
	// Keep the kernel's strict ordering even for a tiny capacity, or the advice
	// cannot be applied.
	if first < 1 {
		first = 1
	}
	if second <= first {
		second = first + 1
	}
	if third <= second {
		third = second + 1
	}
	return Thresholds{First: first, Second: second, Third: third}
}

// arpSysctlLine is the exact command an operator runs, one per threshold.
func arpSysctlLine(t Thresholds) string {
	return fmt.Sprintf("sysctl -w net.ipv4.neigh.default.gc_thresh1=%d "+
		"net.ipv4.neigh.default.gc_thresh2=%d net.ipv4.neigh.default.gc_thresh3=%d",
		t.First, t.Second, t.Third)
}
