package tests

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/aiboxd/aiboxd/demo/internal/layers"
)

func TestSynthIsDeterministic(t *testing.T) {
	dir := t.TempDir()
	if _, err := layers.WriteSynth(dir); err != nil {
		t.Fatalf("WriteSynth: %v", err)
	}
	for _, l := range layers.SynthLayers {
		first, err := os.ReadFile(filepath.Join(dir, l.Name))
		if err != nil {
			t.Fatal(err)
		}
		second, err := layers.SynthBytes(l.Name)
		if err != nil {
			t.Fatalf("SynthBytes(%s): %v", l.Name, err)
		}
		if !bytes.Equal(first, second) {
			t.Errorf("%s: on-disk bytes differ from SynthBytes (not deterministic)", l.Name)
		}
	}
	dir2 := t.TempDir()
	if _, err := layers.WriteSynth(dir2); err != nil {
		t.Fatal(err)
	}
	for _, l := range layers.SynthLayers {
		a, err := os.ReadFile(filepath.Join(dir, l.Name))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir2, l.Name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a, b) {
			t.Errorf("%s: two runs produced different bytes", l.Name)
		}
	}
}

func TestSynthParsesWithArchiveTar(t *testing.T) {
	want := map[string][]string{
		"01-base.tar":     {"a/", "a/gone", "a/stays", "b/", "b/stays", "etc/", "etc/hostname"},
		"02-whiteout.tar": {"a/.wh.gone"},
		"03-opaque.tar":   {"b/", "b/" + layers.OpaqueWhiteout, "b/new"},
	}
	for name, names := range want {
		b, err := layers.SynthBytes(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		tr := tar.NewReader(bytes.NewReader(b))
		var got []string
		for {
			h, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			got = append(got, h.Name)
		}
		if len(got) != len(names) {
			t.Fatalf("%s: got %d entries %v, want %v", name, len(got), got, names)
		}
		for i := range names {
			if got[i] != names[i] {
				t.Errorf("%s: entry %d = %q, want %q", name, i, got[i], names[i])
			}
		}
	}
}

func TestMetaLayerCarriesExpectedAttributes(t *testing.T) {
	b, err := layers.SynthBytes("04-meta.tar")
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(bytes.NewReader(b))
	found := map[string]*tar.Header{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		hc := *h
		found[h.Name] = &hc
	}
	checks := []struct {
		name  string
		typ   byte
		mode  int64
		link  string
		xattr string
	}{
		{"meta/owned", tar.TypeReg, 0o640, "", ""},
		{"meta/setuid", tar.TypeReg, 0o4755, "", ""},
		{"meta/sticky", tar.TypeDir, 0o1777, "", ""},
		{"meta/abs", tar.TypeSymlink, 0o777, "/etc/hostname", ""},
		{"meta/rel", tar.TypeSymlink, 0o777, "../etc/hostname", ""},
		{"meta/h1", tar.TypeReg, 0o644, "", ""},
		{"meta/h2", tar.TypeLink, 0o644, "meta/h1", ""},
		{"meta/fifo", tar.TypeFifo, 0o644, "", ""},
		{"meta/xattr", tar.TypeReg, 0o644, "", "user.test"},
		{"meta/capfile", tar.TypeReg, 0o644, "", "security.capability"},
	}
	for _, c := range checks {
		h, ok := found[c.name]
		if !ok {
			t.Errorf("%s: missing from meta layer", c.name)
			continue
		}
		if h.Typeflag != c.typ {
			t.Errorf("%s: typeflag %q, want %q", c.name, h.Typeflag, c.typ)
		}
		if h.Mode != c.mode {
			t.Errorf("%s: mode %#o, want %#o", c.name, h.Mode, c.mode)
		}
		if h.Linkname != c.link {
			t.Errorf("%s: linkname %q, want %q", c.name, h.Linkname, c.link)
		}
		if h.Uid != 0 || h.Gid != 0 {
			t.Errorf("%s: uid/gid %d/%d, want 0/0", c.name, h.Uid, h.Gid)
		}
		if c.xattr != "" {
			v, ok := h.PAXRecords["SCHILY.xattr."+c.xattr]
			if !ok {
				t.Errorf("%s: missing PAX record SCHILY.xattr.%s", c.name, c.xattr)
			}
			if c.xattr == "security.capability" {
				blob := []byte(v)
				if len(blob) != 20 {
					t.Errorf("capability blob is %d bytes, want 20", len(blob))
				}
				if len(blob) >= 4 {
					magic := uint32(blob[0]) | uint32(blob[1])<<8 | uint32(blob[2])<<16 | uint32(blob[3])<<24
					if magic>>24 != 0x02 {
						t.Errorf("capability magic revision = %#x, want 0x02 (VFS_CAP_REVISION_2)", magic>>24)
					}
					if magic&1 != 1 {
						t.Errorf("capability magic_etc=%#x missing VFS_CAP_FLAGS_EFFECTIVE", magic)
					}
				}
				if len(blob) >= 8 {
					perm := uint32(blob[4]) | uint32(blob[5])<<8 | uint32(blob[6])<<16 | uint32(blob[7])<<24
					if perm != 1<<13 {
						t.Errorf("capability permitted = %#x, want %#x (CAP_NET_RAW)", perm, 1<<13)
					}
				}
			}
		}
	}
}

func TestSynthLayersArePlainTar(t *testing.T) {
	b, err := layers.SynthBytes("01-base.tar")
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > 2 && b[0] == 0x1f && b[1] == 0x8b {
		t.Fatal("base layer is gzipped; -from-tar must consume plain tar")
	}
	if _, err := layers.CountEntries(bytes.NewReader(b)); err != nil {
		t.Fatalf("CountEntries: %v", err)
	}
}
