package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"aiboxd/internal/adapters/outbound/artifacts/runner"
)

// defaultSizeBytes is the artifact the demo measured (64 MiB): large enough for
// alpine:3.20, small enough that a clone is metadata.
// demo/cmd/ingest/main.go:40 ("-size" default "64MiB").
const defaultSizeBytes = 64 << 20

// maxSizeBytes bounds the mkfs retry loop, as the demo does
// (demo/cmd/ingest/main.go:23, :339-341). A tree that does not fit in 1 GiB
// is a bug or a far larger image, not something to keep doubling into.
const maxSizeBytes = 1 << 30

// DefaultSizeBytes and MaxSizeBytes expose the two bounds so the store can
// default the configured size without a second copy of the numbers.
const (
	DefaultSizeBytes = defaultSizeBytes
	MaxSizeBytes     = maxSizeBytes
)

// Pack writes tree into a raw ext4 filesystem at out, growing the target when
// mke2fs reports it is too small.
//
// The argv is the demo's, verbatim: mkfs.ext4 -t ext4 -d <dir> -F -q -m 0 <out>
// (demo/cmd/ingest/main.go:323). -d populates the filesystem straight from the
// directory; the result is a raw filesystem with NO partition table, which is
// what virtio-blk must receive.
//
// A startSize of zero means DefaultSize; maxSize of zero means MaxSize.
func Pack(ctx context.Context, tree, out string, run runner.Runner, startSize, maxSize int64) error {
	size := startSize
	if size <= 0 {
		size = defaultSizeBytes
	}
	if maxSize <= 0 {
		maxSize = maxSizeBytes
	}
	var last error
	for {
		if err := truncateFile(out, size); err != nil {
			return err
		}
		err := run(ctx, "mkfs.ext4", "-t", "ext4", "-d", tree, "-F", "-q", "-m", "0", out)
		if err == nil {
			return nil
		}
		last = err
		if !isSpaceFailure(err) {
			return err
		}
		if size*2 > maxSize {
			return fmt.Errorf("grew past %d bytes without fitting: %w", maxSize, last)
		}
		size *= 2
	}
}

// isSpaceFailure reports whether mkfs.ext4 failed because the target was too
// small, using the markers of the demo's isSpaceFailure
// (demo/cmd/ingest/main.go:349-365) read from the command's stderr.
func isSpaceFailure(err error) bool {
	var ce interface{ StderrText() string }
	if !errors.As(err, &ce) {
		return false
	}
	low := strings.ToLower(ce.StderrText())
	for _, marker := range []string{
		"could not allocate inode in ext2 filesystem",
		"could not allocate block in ext2 filesystem",
		"filesystem too small for a journal",
		"not enough space",
		"no space left on device",
		"does not fit",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

// truncateFile creates or resizes the artifact before mke2fs writes into it,
// as the demo does (demo/cmd/ingest/main.go:367-374).
func truncateFile(p string, size int64) error {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Truncate(size)
}
