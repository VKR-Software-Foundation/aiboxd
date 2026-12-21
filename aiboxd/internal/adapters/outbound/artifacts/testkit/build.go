// Package testkit is the shared fixture the artifact slices' tests use: in-process
// tar layers, a recording image source, and the environment probes (chown,
// reflink, debugfs).
//
// IT IS NOT PRODUCTION CODE AND MUST NEVER BE IMPORTED BY IT. It is a normal
// package rather than a _test.go file because a _test.go file is visible only to
// the package it sits in, and this slice's tests are spread across five packages
// (root, ingest, disk, snapshots, registry). The import guard in tests/ enforces
// the "not production" half; the exported helpers exist only for that reason.
package testkit

import (
	"archive/tar"
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/registry"
	"aiboxd/internal/shared/image"
)

// TarEntry is one entry of a fixture layer. It is a struct of exported fields so
// an ingest test can build a device entry or a symlink without a second helper.
type TarEntry struct {
	Name     string
	Mode     int64
	Body     string
	Typeflag byte
	DevMajor int64
	DevMinor int64
	// Linkname is the LINK TEXT of a TypeSymlink (or TypeLink) entry. Empty for
	// everything else, and ignored when Typeflag names a regular file.
	Linkname string
}

// FixtureLayers are three layers whose ORDER IS OBSERVABLE. Each writes its own
// file (proving presence) AND overwrites the same shared file with a value
// naming the layer, so only applying 1,2,3 leaves shared.txt == "03".
func FixtureLayers() [][]TarEntry {
	return [][]TarEntry{
		{
			{Name: "layer1/", Mode: 0o755},
			{Name: "layer1/only.txt", Mode: 0o644, Body: "one"},
			{Name: "shared.txt", Mode: 0o644, Body: "01"},
		},
		{
			{Name: "layer2/", Mode: 0o755},
			{Name: "layer2/only.txt", Mode: 0o644, Body: "two"},
			{Name: "shared.txt", Mode: 0o644, Body: "02"},
		},
		{
			{Name: "layer3/", Mode: 0o755},
			{Name: "layer3/only.txt", Mode: 0o644, Body: "three"},
			{Name: "shared.txt", Mode: 0o644, Body: "03"},
		},
	}
}

// FixtureImageConfig differs from the zero value in every field, so a test can
// tell "carried through" from "silently defaulted".
func FixtureImageConfig() image.ImageConfig {
	return image.ImageConfig{
		User:       "1000:42",
		Env:        []string{"PATH=/usr/bin:/bin", "LANG=C.UTF-8"},
		WorkingDir: "/srv/app",
		Entrypoint: []string{"/bin/entry"},
		Cmd:        []string{"--serve"},
	}
}

// BuildTar writes entries as a tar stream, in order.
func BuildTar(t *testing.T, entries []TarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		typeflag := e.Typeflag
		if typeflag == 0 {
			typeflag = tar.TypeReg
		}
		hdr := &tar.Header{
			Name: e.Name, Mode: e.Mode, Uid: 0, Gid: 0,
			Typeflag: typeflag,
			Size:     int64(len(e.Body)),
			Devmajor: e.DevMajor,
			Devminor: e.DevMinor,
			Linkname: e.Linkname,
		}
		if strings.HasSuffix(e.Name, "/") {
			hdr.Typeflag = tar.TypeDir
			hdr.Size = 0
		}
		if hdr.Typeflag != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", e.Name, err)
		}
		if hdr.Typeflag == tar.TypeReg && len(e.Body) > 0 {
			if _, err := tw.Write([]byte(e.Body)); err != nil {
				t.Fatalf("tar body %s: %v", e.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	return buf.Bytes()
}

// FixtureSource is a local stand-in for a registry: it records how it was asked
// for things, which is what the ordering and cache tests assert on.
type FixtureSource struct {
	cfg     image.ImageConfig
	Layers  [][]byte
	Wrap    func(index int, read func() ([]byte, error)) func() ([]byte, error)
	WrapCfg func(cfg image.ImageConfig) image.ImageConfig

	mu      sync.Mutex
	pulls   int
	fetches int
	order   []string
}

// NewFixtureSource builds the source from layer entries plus the image config.
func NewFixtureSource(t *testing.T, entries [][]TarEntry, cfg image.ImageConfig) *FixtureSource {
	t.Helper()
	ls := make([][]byte, len(entries))
	for i, e := range entries {
		ls[i] = BuildTar(t, e)
	}
	return &FixtureSource{cfg: cfg, Layers: ls}
}

// Pull returns the fixture config and the ordered layer blobs, counting the call
// so the cache test can prove a second Materialize did not re-pull.
func (s *FixtureSource) Pull(_ context.Context, _ image.ImageRef) (image.ImageConfig, []registry.LayerBlob, error) {
	s.mu.Lock()
	s.pulls++
	s.mu.Unlock()

	cfg := s.cfg
	if s.WrapCfg != nil {
		cfg = s.WrapCfg(cfg)
	}
	s.mu.Lock()
	wrap := s.Wrap
	s.mu.Unlock()

	blobs := make([]registry.LayerBlob, len(s.Layers))
	for i := range s.Layers {
		i := i
		read := func() ([]byte, error) { return s.Layers[i], nil }
		if wrap != nil {
			read = wrap(i, read)
		}
		blobs[i] = registry.LayerBlob{Index: i, Read: read}
	}
	return cfg, blobs, nil
}

// PullCount is how many times Pull was called.
func (s *FixtureSource) PullCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pulls
}

// LayerFetchCount is how many layers were read.
func (s *FixtureSource) LayerFetchCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fetches
}

// ApplyOrder is the layers' read order as a comma-joined string ("1,2,3").
func (s *FixtureSource) ApplyOrder() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.order, ",")
}

// RecordLayerApply is called by the store as each layer is applied.
func (s *FixtureSource) RecordLayerApply(index int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetches++
	s.order = append(s.order, string(rune('1'+index)))
}

// RecordingSource wraps a fixture so layer applications are counted as they
// happen (a LayerBlob's Read is called immediately before Apply).
func RecordingSource(src *FixtureSource) *FixtureSource {
	out := &FixtureSource{cfg: src.cfg, Layers: src.Layers}
	out.Wrap = func(i int, read func() ([]byte, error)) func() ([]byte, error) {
		return func() ([]byte, error) {
			out.RecordLayerApply(i)
			return read()
		}
	}
	return out
}

// MustRef parses a ref or fails the test.
func MustRef(t *testing.T, s string) image.ImageRef {
	t.Helper()
	ref, err := image.ParseImageRef(s)
	if err != nil {
		t.Fatalf("ParseImageRef(%q): %v", s, err)
	}
	return ref
}
