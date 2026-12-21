package tests

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"testing"

	"aiboxd/internal/domain/guestfs"
)

// tarHeaderStream builds a gzip'd stream of n consecutive 512-byte directory
// headers (no tar EOF blocks), so the DECOMPRESSED length is exactly n*512.
// With n = MaxTotal/512 the stream ends exactly at the bound; one more header
// puts it over. Missing EOF blocks are legal for archive/tar: the final Next
// reads at the exact bound and must see EOF, not ErrTooLarge.
func tarHeaderStream(t *testing.T, n int) []byte {
	t.Helper()
	var one bytes.Buffer
	tw := tar.NewWriter(&one)
	if err := tw.WriteHeader(&tar.Header{Name: "d", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatalf("write template header: %v", err)
	}
	block := one.Bytes()
	if len(block) != 512 {
		t.Fatalf("one directory header is %d bytes, want 512", len(block))
	}
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	for i := 0; i < n; i++ {
		if _, err := gz.Write(block); err != nil {
			t.Fatalf("write header %d: %v", i, err)
		}
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return out.Bytes()
}

// TestReadTarGzAcceptsExactlyMaxTotal pins the off-by-one: an archive whose
// decompressed stream is EXACTLY MaxTotal bytes is not over the bound.
func TestReadTarGzAcceptsExactlyMaxTotal(t *testing.T) {
	n := guestfs.MaxTotal / 512
	raw := tarHeaderStream(t, n)
	files, err := guestfs.ReadTarGz(bytes.NewReader(raw), "/")
	if err != nil {
		t.Fatalf("ReadTarGz at exactly MaxTotal (%d decompressed bytes): %v", n*512, err)
	}
	if len(files) != n {
		t.Fatalf("ReadTarGz returned %d entries, want %d", len(files), n)
	}
}

// TestReadTarGzRefusesOneHeaderOverMaxTotal is the other side of the boundary:
// one byte past MaxTotal is ErrTooLarge.
func TestReadTarGzRefusesOneHeaderOverMaxTotal(t *testing.T) {
	n := guestfs.MaxTotal/512 + 1
	raw := tarHeaderStream(t, n)
	_, err := guestfs.ReadTarGz(bytes.NewReader(raw), "/")
	if err == nil {
		t.Fatalf("ReadTarGz accepted %d decompressed bytes, over MaxTotal %d", n*512, guestfs.MaxTotal)
	}
	if !errors.Is(err, guestfs.ErrTooLarge) {
		t.Fatalf("error = %v, want ErrTooLarge", err)
	}
}
