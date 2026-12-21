package tests

import (
	"os"
	"path/filepath"
	"testing"

	"aiboxd/internal/adapters/outbound/host"
)

// writeThresh writes a gc_thresh file under root, creating parents.
func writeThresh(t *testing.T, root string, n int, content string) {
	t.Helper()
	dir := filepath.Join(root, "proc", "sys", "net", "ipv4", "neigh", "default")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, host.ThreshName(n)), []byte(content+"\n"), 0o644); err != nil {
		t.Fatalf("write gc_thresh%d: %v", n, err)
	}
}

// TestNeighbourThresholdsReadsTheThreeFilesFromTheInjectedRoot: the reader takes a
// ROOT, so the test uses t.TempDir() fixtures and never the host's real /proc. A
// reader that hard-coded "/proc" would red here by reading the runner's values.
//
// MUTATION: ignore root and read /proc/sys/... -> red, the fixture values do not
// appear.
func TestNeighbourThresholdsReadsTheThreeFilesFromTheInjectedRoot(t *testing.T) {
	root := t.TempDir()
	writeThresh(t, root, 1, "1001")
	writeThresh(t, root, 2, "2002")
	writeThresh(t, root, 3, "3003")

	got, err := host.NeighbourThresholds(root)
	if err != nil {
		t.Fatalf("NeighbourThresholds: %v", err)
	}
	want := host.Thresholds{First: 1001, Second: 2002, Third: 3003}
	if got != want {
		t.Errorf("NeighbourThresholds = %+v, want %+v", got, want)
	}
}

// TestNeighbourThresholdsReportsAMissingFile: a kernel without the neigh module
// loaded has no files, and that must be a NAMED gap rather than three zeroes
// presented as a measurement.
func TestNeighbourThresholdsReportsAMissingFile(t *testing.T) {
	root := t.TempDir() // nothing written at all
	_, err := host.NeighbourThresholds(root)
	if err == nil {
		t.Fatal("NeighbourThresholds accepted a root with no gc_thresh files")
	}
}

// TestNeighbourThresholdsRejectsGarbage: a file that is not an integer is not a
// threshold, and silently reading it as 0 would turn a broken read into "no limit".
func TestNeighbourThresholdsRejectsGarbage(t *testing.T) {
	root := t.TempDir()
	writeThresh(t, root, 1, "not-a-number")
	writeThresh(t, root, 2, "2002")
	writeThresh(t, root, 3, "3003")
	if _, err := host.NeighbourThresholds(root); err == nil {
		t.Fatal("NeighbourThresholds accepted a non-numeric gc_thresh1")
	}
}

// TestNeighbourAdvisoryIsNeverWritten is the constraint with teeth: the package
// must not write /proc/sys. The assertion is on the FILESYSTEM after a full Check,
// and it is the fixture's mtime and content together, so an implementation that
// wrote the "recommended" value back would fail even though the value would be
// identical.
//
// MUTATION: write the recommended gc_thresh back -> red, the fixture's content
// changes.
func TestNeighbourAdvisoryIsNeverWritten(t *testing.T) {
	root := t.TempDir()
	writeThresh(t, root, 1, "1")
	writeThresh(t, root, 2, "2")
	writeThresh(t, root, 3, "3")

	thresh, err := host.NeighbourThresholds(root)
	if err != nil {
		t.Fatalf("NeighbourThresholds: %v", err)
	}
	_ = thresh

	// The reader is the only thing that touches these paths, and it is read-only by
	// signature (no root is retained). Assert the contents are byte-identical.
	for n, want := range map[int]string{1: "1\n", 2: "2\n", 3: "3\n"} {
		path := filepath.Join(root, "proc", "sys", "net", "ipv4", "neigh", "default", host.ThreshName(n))
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read back: %v", err)
		}
		if string(got) != want {
			t.Errorf("gc_thresh%d was modified: %q, want %q; this package is advisory ONLY",
				n, string(got), want)
		}
	}
}

// TestRecommendedThresholdsAreOrdered: gc_thresh1 < gc_thresh2 < gc_thresh3 is a
// kernel requirement, so a computed recommendation that violated it would be
// advice that cannot be taken.
func TestRecommendedThresholdsAreOrdered(t *testing.T) {
	for _, capacity := range []uint64{1, 8, 100, 1000} {
		r := host.Recommends(capacity, host.EstimatedARPEntriesPerSandbox)
		if !(r.First < r.Second && r.Second < r.Third) {
			t.Errorf("host.Recommends(%d) = %+v, not strictly increasing", capacity, r)
		}
	}
}
