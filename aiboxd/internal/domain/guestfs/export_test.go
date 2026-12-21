package guestfs

import (
	"errors"
	"io"
	"testing"
)

// The single allowed export_test.go white-box suite at the guestfs slice root.
// The decode counter's boundary probe is only reachable with a misbehaving
// reader, which the public ReadTarGz path wraps in compress/gzip and cannot
// supply, so the probe is driven directly here.

// stallThenErrReader returns (0, nil) for the first stalls reads, then fails
// with err. It lets a test prove the boundary probe is bounded without hanging
// the old unbounded implementation.
type stallThenErrReader struct {
	stalls int
	reads  int
	err    error
}

func (r *stallThenErrReader) Read(p []byte) (int, error) {
	r.reads++
	if r.reads <= r.stalls {
		return 0, nil
	}
	return 0, r.err
}

// emptyThenByteReader returns one (0, nil) read, then the supplied byte.
type emptyThenByteReader struct {
	empty bool
}

func (r *emptyThenByteReader) Read(p []byte) (int, error) {
	if !r.empty {
		r.empty = true
		return 0, nil
	}
	if len(p) == 0 {
		return 0, nil
	}
	p[0] = 'x'
	return 1, nil
}

// TestDecompressedCounterProbeIsBounded pins that the boundary probe at
// MaxTotal cannot spin forever on a reader that keeps returning (0, nil).
func TestDecompressedCounterProbeIsBounded(t *testing.T) {
	sentinel := errors.New("reader exhausted")
	r := &stallThenErrReader{stalls: 1000, err: sentinel}
	c := &decompressedCounter{r: r, remaining: 0}
	_, err := c.Read(make([]byte, 1))
	if !errors.Is(err, io.ErrNoProgress) {
		t.Fatalf("probe error = %v, want io.ErrNoProgress after a bounded number of empty reads", err)
	}
	if r.reads >= r.stalls {
		t.Fatalf("probe read the stalling reader %d times before stopping, want a bound well below %d",
			r.reads, r.stalls)
	}
}

// TestDecompressedCounterProbeToleratesOneEmptyRead pins that a single
// (0, nil) read is not treated as no progress: the next read's byte must still
// be reported as over-limit.
func TestDecompressedCounterProbeToleratesOneEmptyRead(t *testing.T) {
	c := &decompressedCounter{r: &emptyThenByteReader{}, remaining: 0}
	_, err := c.Read(make([]byte, 1))
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("probe error = %v, want ErrTooLarge when a byte exists after one empty read", err)
	}
}
