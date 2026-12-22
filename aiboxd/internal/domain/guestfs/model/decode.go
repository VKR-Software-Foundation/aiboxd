package model

// The filesystem write route's DECODE half: the gzip+tar stream, the two size
// bounds on it, and the resolution of every entry to an absolute guest path under
// the caller's base.
//
// The other half of the route — the argv that installs a file once its bytes are
// decoded — is in write_plan.go, together with the wire-shape notes for the
// request itself.

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"path"
)

// ReadTarGz decodes the archive and resolves every entry to an absolute guest path
// under base.
//
// A tar entry normally denotes a file or a directory. Anything else — a symlink, a
// hardlink, a device node — is refused rather than skipped: a skipped entry makes
// the response claim success for content that is not there, and the sandbox has no
// egress to fetch it another way.
func ReadTarGz(r io.Reader, base string) ([]GuestFile, error) {
	gz, err := gzip.NewReader(io.LimitReader(r, MaxBody))
	if err != nil {
		return nil, err
	}
	defer func() { _ = gz.Close() }()

	// Every byte the tar layer consumes passes through counter, so the total is
	// measured on the DECOMPRESSED stream by construction: there is no second
	// path by which an entry's content can be read without being counted.
	counter := NewDecompressedCounter(gz, MaxTotal)
	var out []GuestFile
	tr := tar.NewReader(counter)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}

		// normalizePath can return "." for an entry naming the base itself; the
		// tar writer never emits it, and the base is the sandbox's own directory,
		// so there is nothing to create.
		name := path.Clean(h.Name)
		if name == "." || name == "/" {
			continue
		}

		abs, err := ResolveUnderBase(base, name)
		if err != nil {
			return nil, err
		}
		if len(abs) >= writePathMax {
			return nil, fmt.Errorf("%w: entry %q resolves to a %d-byte path; the guest PATH_MAX "+
				"is %d bytes including its NUL", ErrBadPath, h.Name, len(abs), writePathMax)
		}

		switch h.Typeflag {
		case tar.TypeDir:
			out = append(out, GuestFile{
				Path: abs,
				Mode: uint32(h.Mode) & 0o7777,
				Uid:  int32(h.Uid),
				Gid:  int32(h.Gid),
				Dir:  true,
			})
		case tar.TypeReg:
			// Bound the entry BEFORE allocating for it: the header's Size is
			// attacker-supplied, so a 1 TiB claim must be refused rather than
			// attempted. Then read through the total limit with a per-entry cap, so
			// neither a single huge entry nor many medium ones can exhaust the
			// heap.
			if h.Size > MaxEntry {
				return nil, fmt.Errorf("%w: entry %q declares %d bytes, more than the %d this "+
					"endpoint accepts per entry", ErrTooLarge, h.Name, h.Size, int64(MaxEntry))
			}
			data, err := readBounded(tr, MaxEntry)
			if err != nil {
				if errors.Is(err, ErrTooLarge) {
					return nil, fmt.Errorf("%w: entry %q", err, h.Name)
				}
				return nil, err
			}
			out = append(out, GuestFile{
				Path:    abs,
				Mode:    uint32(h.Mode) & 0o7777,
				Uid:     int32(h.Uid),
				Gid:     int32(h.Gid),
				Content: data,
			})
		default:
			return nil, fmt.Errorf("entry %q has unsupported tar type %q; only files and directories can be written", h.Name, h.Typeflag)
		}
	}
}

// DecompressedCounter enforces MaxTotal on the DECOMPRESSED stream.
//
// It sits between gzip and the tar reader, so it sees every decompressed byte in
// order — headers and file content alike — and refuses the archive once the
// running total would exceed the bound. Refusing in Read (rather than after the
// fact) is what makes the bound hold while memory is being allocated rather than
// after it already has been.
//
// tar.Reader propagates a Read error verbatim, so ErrTooLarge reaches ReadTarGz's
// caller and is mapped to a 4xx.
//
// It is exported so the slice's tests can drive the boundary probe directly with
// a misbehaving reader that ReadTarGz's compress/gzip wrapper cannot supply.
type DecompressedCounter struct {
	r         io.Reader
	remaining int
}

// NewDecompressedCounter wraps r so at most remaining decompressed bytes are read
// before ErrTooLarge is returned.
func NewDecompressedCounter(r io.Reader, remaining int) *DecompressedCounter {
	return &DecompressedCounter{r: r, remaining: remaining}
}

// probeEmptyReadLimit bounds the boundary probe: a reader that keeps returning
// (0, nil) is broken, and spinning on it would hang the request forever.
const probeEmptyReadLimit = 100

func (c *DecompressedCounter) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if c.remaining <= 0 {
		// The stream has consumed MaxTotal bytes. That is legal if the archive
		// ends here: probe one byte to tell EOF apart from an over-limit stream,
		// and report ErrTooLarge only when a byte actually exists past the bound.
		var probe [1]byte
		for empty := 0; ; {
			n, err := c.r.Read(probe[:])
			if n > 0 {
				return 0, ErrTooLarge
			}
			if err != nil {
				return 0, err
			}
			empty++
			if empty >= probeEmptyReadLimit {
				return 0, io.ErrNoProgress
			}
		}
	}
	if len(p) > c.remaining {
		p = p[:c.remaining]
	}
	n, err := c.r.Read(p)
	c.remaining -= n
	return n, err
}

// readBounded is io.ReadAll with a hard cap: it returns ErrTooLarge rather than
// growing past limit. It pre-sizes to the cap ONLY when the stream is shorter than
// that, so an undersized entry does not cost a full-limit allocation.
func readBounded(r io.Reader, limit int) ([]byte, error) {
	buf := bytes.NewBuffer(make([]byte, 0, 4096))
	written, err := io.Copy(buf, io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if written > int64(limit) {
		return nil, fmt.Errorf("%w: entry data exceeds %d bytes", ErrTooLarge, int64(limit))
	}
	return buf.Bytes(), nil
}
