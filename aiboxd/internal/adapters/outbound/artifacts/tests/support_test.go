package tests

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts"
	"aiboxd/internal/adapters/outbound/artifacts/layout"
	"aiboxd/internal/adapters/outbound/artifacts/registry"
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
)

// This slice's tests are black-box: they live in tests/ as package tests and
// drive the artifacts facade plus the promoted seams (Config.Source,
// Config.Strip, Config.InUserNS, Store.ArtifactDir, Store.ImageRoot,
// Store.ApplyLayers, Store.Build and Store.InUserNS). The materialisation tests
// still assert the exact on-disk layout, including the mknod/chown paths the
// pipeline reaches, but through those exported seams rather than package-private
// fields. The purely leaf-level tests — ingest's own decisions, registry's ref
// resolution — live in their own subpackages.
// They are grouped by behaviour, not by source file.

// Shared fixtures: in-process tar layers, a recording image source, the store builders, and the environment probes (chown, reflink, debugfs).

type tarEntry struct {
	name     string
	mode     int64
	body     string
	typeflag byte
	devMajor int64
	devMinor int64
	// linkname is the LINK TEXT of a TypeSymlink (or TypeLink) entry. Empty for
	// everything else, and ignored when typeflag names a regular file.
	linkname string
}

// fixtureLayers are three layers whose ORDER IS OBSERVABLE. Each writes its own
// file (proving presence) AND overwrites the same shared file with a value
// naming the layer, so only applying 1,2,3 leaves shared.txt == "03".
func fixtureLayers() [][]tarEntry {
	return [][]tarEntry{
		{
			{name: "layer1/", mode: 0o755},
			{name: "layer1/only.txt", mode: 0o644, body: "one"},
			{name: "shared.txt", mode: 0o644, body: "01"},
		},
		{
			{name: "layer2/", mode: 0o755},
			{name: "layer2/only.txt", mode: 0o644, body: "two"},
			{name: "shared.txt", mode: 0o644, body: "02"},
		},
		{
			{name: "layer3/", mode: 0o755},
			{name: "layer3/only.txt", mode: 0o644, body: "three"},
			{name: "shared.txt", mode: 0o644, body: "03"},
		},
	}
}

// fixtureImageConfig differs from the zero value in every field, so a test can
// tell "carried through" from "silently defaulted".
func fixtureImageConfig() image.ImageConfig {
	return image.ImageConfig{
		User:       "1000:42",
		Env:        []string{"PATH=/usr/bin:/bin", "LANG=C.UTF-8"},
		WorkingDir: "/srv/app",
		Entrypoint: []string{"/bin/entry"},
		Cmd:        []string{"--serve"},
	}
}

func buildTar(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		typeflag := e.typeflag
		if typeflag == 0 {
			typeflag = tar.TypeReg
		}
		hdr := &tar.Header{
			Name: e.name, Mode: e.mode, Uid: 0, Gid: 0,
			Typeflag: typeflag,
			Size:     int64(len(e.body)),
			Devmajor: e.devMajor,
			Devminor: e.devMinor,
			Linkname: e.linkname,
		}
		if strings.HasSuffix(e.name, "/") {
			hdr.Typeflag = tar.TypeDir
			hdr.Size = 0
		}
		if hdr.Typeflag != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", e.name, err)
		}
		if hdr.Typeflag == tar.TypeReg && len(e.body) > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatalf("tar body %s: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar close: %v", err)
	}
	return buf.Bytes()
}

// fixtureSource is a local stand-in for a registry: it records how it was asked
// for things, which is what the ordering and cache tests assert on.
type fixtureSource struct {
	cfg    image.ImageConfig
	layers [][]byte

	mu      sync.Mutex
	pulls   int
	fetches int
	order   []string
}

func newFixtureSource(t *testing.T, entries [][]tarEntry, cfg image.ImageConfig) *fixtureSource {
	t.Helper()
	ls := make([][]byte, len(entries))
	for i, e := range entries {
		ls[i] = buildTar(t, e)
	}
	return &fixtureSource{cfg: cfg, layers: ls}
}

// Pull returns the fixture config and the ordered layer blobs, counting the
// call so the cache test can prove a second Materialize did not re-pull.
func (s *fixtureSource) Pull(_ context.Context, _ image.ImageRef) (image.ImageConfig, []registry.LayerBlob, error) {
	s.mu.Lock()
	s.pulls++
	s.mu.Unlock()

	blobs := make([]registry.LayerBlob, len(s.layers))
	for i := range s.layers {
		i := i
		blobs[i] = registry.LayerBlob{Index: i, Read: func() ([]byte, error) { return s.layers[i], nil }}
	}
	return s.cfg, blobs, nil
}

func (s *fixtureSource) pullCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pulls
}

func (s *fixtureSource) layerFetchCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fetches
}

func (s *fixtureSource) applyOrder() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.order, ",")
}

// recordLayerApply is called by the store as each layer is applied.
func (s *fixtureSource) recordLayerApply(index int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fetches++
	s.order = append(s.order, string(rune('1'+index)))
}

// assertInImage fails unless path exists in the ext4 image at image.
func assertInImage(t *testing.T, image, path string) {
	t.Helper()
	uid, gid := inImageOwner(t, image, path)
	_ = uid
	_ = gid
}

// inImageOwner returns the uid and gid of path in the ext4 image, read with
// debugfs (no mount, so no privilege and no loop device).
func inImageOwner(t *testing.T, image, path string) (uint32, uint32) {
	t.Helper()
	out, err := exec.Command("debugfs", "-R", "stat "+path, image).CombinedOutput()
	if err != nil {
		t.Fatalf("debugfs stat %s in %s: %v: %s", path, image, err, out)
	}
	s := string(out)
	if strings.Contains(s, "File not found") {
		t.Fatalf("%s is NOT in the built image: the artifact does not carry it "+
			"(debugfs: %s)", path, strings.TrimSpace(s))
	}
	return parseDebugfsOwner(t, s)
}

func mustRef(t *testing.T, s string) image.ImageRef {
	t.Helper()
	ref, err := image.ParseImageRef(s)
	if err != nil {
		t.Fatalf("ParseImageRef(%q): %v", s, err)
	}
	return ref
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// sanitiseSlug is layout.SanitiseSlug. The layout tests name the readable slug
// the cache key carries, and this keeps that reference short while the value is
// still defined once, in the layout package that owns it.
func sanitiseSlug(ref image.ImageRef) string { return layout.SanitiseSlug(ref) }

// newTestStoreWithConfig builds a Store from cfg, filling the deployment assets
// and a fresh reflink-capable root when the caller leaves them empty.
func newTestStoreWithConfig(t *testing.T, cfg artifacts.Config) *artifacts.Store {
	t.Helper()
	if cfg.Root == "" {
		cfg.Root = reflinkTempDir(t)
	}
	if cfg.KernelPath == "" {
		cfg.KernelPath = testKernelPath
	}
	if cfg.GuestRootFSPath == "" {
		cfg.GuestRootFSPath = testGuestRootFSPath
	}
	store, err := artifacts.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return store
}

// newTestStoreWithSource builds a Store over a fresh root with the given image
// source.
func newTestStoreWithSource(t *testing.T, source registry.Puller) *artifacts.Store {
	t.Helper()
	return newTestStoreWithConfig(t, artifacts.Config{Source: source})
}

// newTestStore builds a Store over a fresh root with the fixture source, the
// real exec runner (so mkfs.ext4 actually runs — that is the point of the
// ext4 test) and the fixture's ordering hook.
func newTestStore(t *testing.T, src *fixtureSource) *artifacts.Store {
	t.Helper()
	return newTestStoreWithPolicy(t, src, kernel.DefaultUserGroupPolicy)
}

// newTestStoreWithPolicy builds a Store over a fresh root with the fixture
// source, the real exec runner (so mkfs.ext4 actually runs — that is the point
// of the ext4 test) and the fixture's ordering hook.
func newTestStoreWithPolicy(t *testing.T, src *fixtureSource, policy kernel.UserGroupPolicy) *artifacts.Store {
	t.Helper()
	return newTestStoreWithConfig(t, artifacts.Config{
		Source:          &recordingSource{fixtureSource: src},
		UserGroupPolicy: policy,
	})
}

// recordingSource wraps the fixture so layer applications are counted as they
// happen (LayerBlob.Read is called immediately before Apply).
type recordingSource struct {
	*fixtureSource
}

func (r *recordingSource) Pull(ctx context.Context, ref image.ImageRef) (image.ImageConfig, []registry.LayerBlob, error) {
	cfg, blobs, err := r.fixtureSource.Pull(ctx, ref)
	if err != nil {
		return cfg, nil, err
	}
	wrapped := make([]registry.LayerBlob, len(blobs))
	for i, b := range blobs {
		b := b
		wrapped[i] = registry.LayerBlob{Index: b.Index, Read: func() ([]byte, error) {
			r.fixtureSource.recordLayerApply(b.Index)
			return b.Read()
		}}
	}
	return cfg, wrapped, nil
}

// parseDebugfsOwner reads the "User:  N   Group:  N" line of `debugfs stat`.
func parseDebugfsOwner(t *testing.T, out string) (uint32, uint32) {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "User:") {
			continue
		}
		fields := strings.Fields(line)
		// "User:", "<uid>", "Group:", "<gid>", ...
		if len(fields) < 4 || fields[2] != "Group:" {
			break
		}
		uid, err := strconv.ParseUint(fields[1], 10, 32)
		if err != nil {
			t.Fatalf("parse uid from %q: %v", line, err)
		}
		gid, err := strconv.ParseUint(fields[3], 10, 32)
		if err != nil {
			t.Fatalf("parse gid from %q: %v", line, err)
		}
		return uint32(uid), uint32(gid)
	}
	t.Fatalf("debugfs stat output has no User/Group line:\n%s", out)
	return 0, 0
}

// canChownTo reports whether this process can chown a file it owns to uid:gid.
// It is the honest probe for "does the user namespace map this id", which
// decides whether an ownership assertion is about the pipeline or about the
// sandbox we happen to run in.
func canChownTo(uid, gid int) bool {
	dir, err := os.MkdirTemp("", "chown-probe-")
	if err != nil {
		return false
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "probe")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		return false
	}
	return os.Chown(p, uid, gid) == nil
}

// requireApplyCapable skips t when this process cannot chown to arbitrary uids,
// which archive.Apply needs to preserve a layer's ownership. Mirrors
// demo/internal/layers/tests/apply_test.go:14-29: run `unshare -r go test ./...`
// when not root.
func requireApplyCapable(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "probe")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(p, 0, 0); err != nil {
		t.Skipf("cannot chown in this environment (%v); run `unshare -r go test ./...`", err)
	}
}

// errFakeExit1 stands in for cp's exit status in the failure-path test.
var errFakeExit1 = errors.New("exit status 1")

func errorsIsReflink(err error) bool { return errors.Is(err, artifacts.ErrReflinkUnsupported) }

// reflinkTempDir returns a temp directory under the repository home tree.
//
// It deliberately does NOT use t.TempDir() blindly: /tmp is tmpfs in this
// environment and tmpfs cannot reflink. The home tree is btrfs here. Override
// with AIBOXD_REFLINK_TMPDIR when the layout differs.
func reflinkTempDir(t *testing.T) string {
	t.Helper()
	base := os.Getenv("AIBOXD_REFLINK_TMPDIR")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatalf("UserHomeDir: %v", err)
		}
		base = filepath.Join(home, ".cache", "aiboxd-artifact-tests")
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", base, err)
	}
	dir, err := os.MkdirTemp(base, "artifacts-")
	if err != nil {
		t.Fatalf("MkdirTemp in %s: %v", base, err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// requireReflink skips t when dir's filesystem cannot satisfy
// `cp --reflink=always`. The probe is the very command the pipeline runs, so
// the skip condition cannot drift from the thing under test.
func requireReflink(t *testing.T, dir string) {
	t.Helper()
	src := filepath.Join(dir, "reflink-probe-src")
	dst := filepath.Join(dir, "reflink-probe-dst")
	if err := os.WriteFile(src, []byte("probe"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(src)
	defer os.Remove(dst)
	if out, err := exec.Command("cp", "--reflink=always", src, dst).CombinedOutput(); err != nil {
		t.Skipf("filesystem at %s does not support reflink (cp --reflink=always: %v: %s); "+
			"set AIBOXD_REFLINK_TMPDIR to a btrfs/xfs directory", dir, err, out)
	}
}

// mknodChar creates a character device node at path, major:minor, with the given
// permission bits.
//
// It exists so TestIngestRefusesCharDevice can build the node where containerd
// would have built it. It is a test helper (file name `_test.go`) and uses the
// stdlib's syscall.Mknod, so nothing is added to the production build and no
// dependency is added to go.mod.
func mknodChar(path string, major, minor uint32, perm uint32) error {
	return syscall.Mknod(path, syscall.S_IFCHR|perm, int(mkdev(major, minor)))
}

// mkdev encodes major:minor as a Linux dev_t (glibc's gnu_dev_makedev): minor
// bits 0-7 and 20-31, major bits 8-19 and 32-63.
func mkdev(major, minor uint32) uint64 {
	return uint64(minor&0xff) | uint64(major&0xfff)<<8 |
		uint64(minor&^0xff)<<12 | uint64(major&^0xfff)<<32
}

// The two deployment assets every test store is built with. They are host
// paths, never paths an image supplies: -kernel and -rootfs name files the
// operator has, and the store's job is to report them, not to invent them.
const (
	testKernelPath      = "/opt/kata/vmlinux.container"
	testGuestRootFSPath = "/opt/kata/p1.erofs"
)
