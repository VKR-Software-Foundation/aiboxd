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
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/disk"
	"aiboxd/internal/adapters/outbound/artifacts/layout"
	"aiboxd/internal/adapters/outbound/artifacts/registry"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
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

// ReadFile reads p as a string or fails the test.
func ReadFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return string(b)
}

// EqualStrings compares two string slices element-wise.
func EqualStrings(a, b []string) bool {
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

// AssertInImage fails unless path exists in the ext4 image at image.
func AssertInImage(t *testing.T, image, path string) {
	t.Helper()
	uid, gid := InImageOwner(t, image, path)
	_ = uid
	_ = gid
}

// InImageOwner returns the uid and gid of path in the ext4 image, read with
// debugfs (no mount, so no privilege and no loop device).
func InImageOwner(t *testing.T, image, path string) (uint32, uint32) {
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
	return ParseDebugfsOwner(t, s)
}

// ParseDebugfsOwner reads the "User:  N   Group:  N" line of `debugfs stat`.
func ParseDebugfsOwner(t *testing.T, out string) (uint32, uint32) {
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

// CanChownTo reports whether this process can chown a file it owns to uid:gid.
// It is the honest probe for "does the user namespace map this id", which
// decides whether an ownership assertion is about the pipeline or about the
// sandbox we happen to run in.
func CanChownTo(uid, gid int) bool {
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

// RequireApplyCapable skips t when this process cannot chown to arbitrary uids,
// which containerd's archive.Apply needs to preserve a layer's ownership.
// Mirrors demo/internal/layers/apply_test.go:13-28: run `unshare -r go test
// ./...` when not root.
func RequireApplyCapable(t *testing.T) {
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

// ErrFakeExit1 stands in for cp's exit status in the failure-path tests.
var ErrFakeExit1 = errors.New("exit status 1")

// ErrorsIsReflink reports whether err wraps disk.ErrReflinkUnsupported.
func ErrorsIsReflink(err error) bool { return errors.Is(err, disk.ErrReflinkUnsupported) }

// ReflinkTempDir returns a temp directory under the repository home tree.
//
// It deliberately does NOT use t.TempDir() blindly: /tmp is tmpfs in this
// environment and tmpfs cannot reflink. The home tree is btrfs here. Override
// with AIBOXD_REFLINK_TMPDIR when the layout differs.
func ReflinkTempDir(t *testing.T) string {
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

// RequireReflink skips t when dir's filesystem cannot satisfy
// `cp --reflink=always`. The probe is the very command the pipeline runs, so
// the skip condition cannot drift from the thing under test.
func RequireReflink(t *testing.T, dir string) {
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

// MknodChar creates a character device node at path, major:minor, with the given
// permission bits.
//
// It exists so a test can build the node where containerd would have built it.
// It uses the stdlib's syscall.Mknod, so nothing is added to go.mod.
func MknodChar(path string, major, minor uint32, perm uint32) error {
	return syscall.Mknod(path, syscall.S_IFCHR|perm, int(Mkdev(major, minor)))
}

// Mkdev encodes major:minor as a Linux dev_t (glibc's gnu_dev_makedev): minor
// bits 0-7 and 20-31, major bits 8-19 and 32-63.
func Mkdev(major, minor uint32) uint64 {
	return uint64(minor&0xff) | uint64(major&0xfff)<<8 |
		uint64(minor&^0xff)<<12 | uint64(major&^0xfff)<<32
}

// The two deployment assets every test store is built with. They are host
// paths, never paths an image supplies: -kernel and -rootfs name files the
// operator has, and the store's job is to report them, not to invent them.
const (
	TestKernelPath      = "/opt/kata/vmlinux.container"
	TestGuestRootFSPath = "/opt/kata/p1.erofs"
)

// RepresentableUser is the User to give a fixture whose test is NOT about
// ownership: the configured one when this environment can chown to it, and root
// otherwise. A user namespace with one subuid/subgid range maps only 0:0, so a
// fixture that insists on 1000:42 would fail on the environment rather than on
// the pipeline under test.
func RepresentableUser(t *testing.T, cfg image.ImageConfig) image.ImageConfig {
	t.Helper()
	uid, gid, err := cfg.UserIDs(kernel.DefaultUserGroupPolicy)
	if err != nil {
		t.Fatalf("UserIDs: %v", err)
	}
	if !CanChownTo(int(uid), int(gid)) {
		cfg.User = ""
	}
	return cfg
}

// TreeSnapshot lists every path under dir, relative to it, sorted. It is the
// evidence for "nothing was left behind": an absent dir and an empty dir are the
// same answer.
func TreeSnapshot(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.Walk(dir, func(p string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		rel, relErr := filepath.Rel(dir, p)
		if relErr != nil {
			return relErr
		}
		out = append(out, rel)
		return nil
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		t.Fatalf("walk %q: %v", dir, err)
	}
	return out
}

// EqualStringSlices compares two snapshots element-wise; both are sorted by
// filepath.Walk's lexical order.
func EqualStringSlices(a, b []string) bool {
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

// The subtrees, so a test names the directory it means rather than a literal.
// ImageTreeRoot and SandboxTreeRoot take the root rather than a store, because
// the root package's Store is not importable from here (that would be a cycle).
func ImageTreeRoot(root string) string   { return layout.ImageRoot(root) }
func SandboxTreeRoot(root string) string { return layout.SandboxRoot(root) }

// Escapes reports whether a filepath.Rel result leaves its parent: it is ".." or
// starts with "../". Testing for a ".." PREFIX instead would reject a legal
// filename that merely begins with dots, such as "...x".
func Escapes(rel string) bool {
	return rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// AssertInside fails unless child is strictly inside parent.
func AssertInside(t *testing.T, child, parent, what string) {
	t.Helper()
	rel, err := filepath.Rel(parent, child)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		t.Fatalf("%s = %q is not inside %q (rel=%q, err=%v)", what, child, parent, rel, err)
	}
}

// ArtifactPath is the packed image's path inside a cache directory.
func ArtifactPath(dir string) string { return filepath.Join(dir, "rootfs.ext4") }

// Artifact is re-exported so a test names one type for the boot paths.
type Artifact = sandbox.Artifact
