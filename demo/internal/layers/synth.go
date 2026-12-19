package layers

import (
	"archive/tar"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// SynthModTime is fixed so generated tars are byte-stable across runs.
var SynthModTime = time.Unix(1700000000, 0).UTC()

const (
	WhiteoutPrefix   = ".wh."
	OpaqueWhiteout   = ".wh..wh..opq"
	capNetRawFlag    = 1 << 13
	vfsCapRevision2  = 0x02000000
	vfsCapFlagEffSet = 0x00000001
)

func capNetRawBlob() []byte {
	b := make([]byte, 20)
	binary.LittleEndian.PutUint32(b[0:], vfsCapRevision2|vfsCapFlagEffSet)
	binary.LittleEndian.PutUint32(b[4:], capNetRawFlag)
	binary.LittleEndian.PutUint32(b[8:], 0)
	binary.LittleEndian.PutUint32(b[12:], 0)
	binary.LittleEndian.PutUint32(b[16:], 0)
	return b
}

type entry struct {
	hdr  *tar.Header
	body []byte
}

func writeTar(path string, entries []entry) error {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := *e.hdr
		h.Format = tar.FormatPAX
		h.ModTime = SynthModTime
		h.AccessTime = time.Time{}
		h.ChangeTime = time.Time{}
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(&h); err != nil {
			return fmt.Errorf("write header %s: %w", h.Name, err)
		}
		if h.Typeflag == tar.TypeReg && len(e.body) > 0 {
			if _, err := tw.Write(e.body); err != nil {
				return fmt.Errorf("write body %s: %w", h.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func dir(name string) entry {
	return entry{hdr: &tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755, Uid: 0, Gid: 0}}
}

func reg(name string, body string, mode int64) entry {
	return entry{
		hdr:  &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Uid: 0, Gid: 0},
		body: []byte(body),
	}
}

func baseEntries() []entry {
	return []entry{
		dir("a/"),
		reg("a/gone", "bye\n", 0o644),
		reg("a/stays", "keep\n", 0o644),
		dir("b/"),
		reg("b/stays", "keep\n", 0o644),
		dir("etc/"),
		reg("etc/hostname", "demo", 0o644),
	}
}

func whiteoutEntries() []entry {
	return []entry{
		entry{hdr: &tar.Header{Name: "a/.wh.gone", Typeflag: tar.TypeReg, Mode: 0o644, Uid: 0, Gid: 0}},
	}
}

func opaqueEntries() []entry {
	return []entry{
		dir("b/"),
		entry{hdr: &tar.Header{Name: "b/" + OpaqueWhiteout, Typeflag: tar.TypeReg, Mode: 0o644, Uid: 0, Gid: 0}},
		reg("b/new", "fresh\n", 0o644),
	}
}

func metaEntries() []entry {
	xattr := []tar.Header{
		{Name: "meta/xattr", Typeflag: tar.TypeReg, Mode: 0o644,
			PAXRecords: map[string]string{"SCHILY.xattr.user.test": "yes"}},
		{Name: "meta/capfile", Typeflag: tar.TypeReg, Mode: 0o644,
			PAXRecords: map[string]string{"SCHILY.xattr.security.capability": string(capNetRawBlob())}},
	}
	return []entry{
		dir("meta/"),
		reg("meta/owned", "owned\n", 0o640),
		reg("meta/setuid", "suid\n", 0o4755),
		entry{hdr: &tar.Header{Name: "meta/sticky", Typeflag: tar.TypeDir, Mode: 0o1777, Uid: 0, Gid: 0}},
		entry{hdr: &tar.Header{Name: "meta/abs", Typeflag: tar.TypeSymlink, Linkname: "/etc/hostname", Mode: 0o777}},
		entry{hdr: &tar.Header{Name: "meta/rel", Typeflag: tar.TypeSymlink, Linkname: "../etc/hostname", Mode: 0o777}},
		reg("meta/h1", "linked\n", 0o644),
		entry{hdr: &tar.Header{Name: "meta/h2", Typeflag: tar.TypeLink, Linkname: "meta/h1", Mode: 0o644}},
		entry{hdr: &tar.Header{Name: "meta/fifo", Typeflag: tar.TypeFifo, Mode: 0o644}},
		entry{hdr: &xattr[0]},
		entry{hdr: &xattr[1]},
	}
}

// SynthLayers is the fixed set of layer files and their contents.
var SynthLayers = []struct {
	Name    string
	Entries func() []entry
}{
	{"01-base.tar", baseEntries},
	{"02-whiteout.tar", whiteoutEntries},
	{"03-opaque.tar", opaqueEntries},
	{"04-meta.tar", metaEntries},
}

// WriteSynth writes the synthetic layer tars into dir and returns their names in order.
func WriteSynth(dir string) ([]string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var names []string
	for _, l := range SynthLayers {
		if err := writeTar(filepath.Join(dir, l.Name), l.Entries()); err != nil {
			return names, err
		}
		names = append(names, l.Name)
	}
	return names, nil
}

type Synth struct {
	Name    string
	Entries int
}

// SynthBytes returns the exact bytes of a named synthetic layer, for tests.
func SynthBytes(name string) ([]byte, error) {
	for _, l := range SynthLayers {
		if l.Name != name {
			continue
		}
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		for _, e := range l.Entries() {
			h := *e.hdr
			h.Format = tar.FormatPAX
			h.ModTime = SynthModTime
			if h.Typeflag == tar.TypeReg {
				h.Size = int64(len(e.body))
			}
			if err := tw.WriteHeader(&h); err != nil {
				return nil, err
			}
			if h.Typeflag == tar.TypeReg && len(e.body) > 0 {
				if _, err := tw.Write(e.body); err != nil {
					return nil, err
				}
			}
		}
		if err := tw.Close(); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}
	return nil, fmt.Errorf("unknown layer %q", name)
}

// CountEntries reports how many tar headers a tar stream holds.
func CountEntries(r io.Reader) (int, error) {
	tr := tar.NewReader(r)
	n := 0
	for {
		_, err := tr.Next()
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		n++
	}
}
