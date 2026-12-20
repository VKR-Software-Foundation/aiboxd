package extract

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"

	"github.com/klauspost/compress/zstd"
)

// openArchive returns a reader over the tar stream, choosing the decompressor
// by magic bytes rather than by extension: the pinned archive is zstd today,
// and a mislabelled file must still be read correctly or refused clearly.
func openArchive(path string) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open archive: %w", err)
	}
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		f.Close()
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, fmt.Errorf("rewind %s: %w", path, err)
	}

	switch {
	case magic[0] == 0x28 && magic[1] == 0xB5 && magic[2] == 0x2F && magic[3] == 0xFD:
		zr, err := zstd.NewReader(f)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("zstd reader for %s: %w", path, err)
		}
		return &compoundReadCloser{zr: zr, f: f}, nil
	case magic[0] == 0x1F && magic[1] == 0x8B:
		gz, err := gzip.NewReader(f)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("gzip reader for %s: %w", path, err)
		}
		return &gzipReadCloser{gz: gz, f: f}, nil
	default:
		f.Close()
		return nil, fmt.Errorf("%s is neither zstd nor gzip (magic %x)", path, magic)
	}
}

// compoundReadCloser closes the zstd decoder AND the file it read.
type compoundReadCloser struct {
	zr *zstd.Decoder
	f  *os.File
}

func (c *compoundReadCloser) Read(p []byte) (int, error) { return c.zr.Read(p) }
func (c *compoundReadCloser) Close() error {
	c.zr.Close()
	return c.f.Close()
}

// gzipReadCloser closes the gzip reader AND the file it read.
type gzipReadCloser struct {
	gz *gzip.Reader
	f  *os.File
}

func (c *gzipReadCloser) Read(p []byte) (int, error) { return c.gz.Read(p) }
func (c *gzipReadCloser) Close() error {
	c.gz.Close()
	return c.f.Close()
}
