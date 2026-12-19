package artifacts

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"aiboxd/internal/domain"
)

// ---------------------------------------------------------------------------
// Fixtures
//
// Layers are built in-process with archive/tar, so no test needs a registry or
// the network. The demo drives the same pipeline from a directory of tars
// (demo/cmd/ingest/main.go:103-104, applyFromDir :169-222); these fixtures are
// that shape: an ordered list of layer tars applied in sequence.
// ---------------------------------------------------------------------------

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
func fixtureImageConfig() domain.ImageConfig {
	return domain.ImageConfig{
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
	cfg    domain.ImageConfig
	layers [][]byte

	mu      sync.Mutex
	pulls   int
	fetches int
	order   []string
}

func newFixtureSource(t *testing.T, entries [][]tarEntry, cfg domain.ImageConfig) *fixtureSource {
	t.Helper()
	ls := make([][]byte, len(entries))
	for i, e := range entries {
		ls[i] = buildTar(t, e)
	}
	return &fixtureSource{cfg: cfg, layers: ls}
}

// pull returns the fixture config and the ordered layer blobs, counting the
// call so the cache test can prove a second Materialize did not re-pull.
func (s *fixtureSource) pull(_ context.Context, _ domain.ImageRef) (domain.ImageConfig, []layerBlob, error) {
	s.mu.Lock()
	s.pulls++
	s.mu.Unlock()

	blobs := make([]layerBlob, len(s.layers))
	for i := range s.layers {
		i := i
		blobs[i] = layerBlob{index: i, read: func() ([]byte, error) { return s.layers[i], nil }}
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

// ---------------------------------------------------------------------------
// TestIngestAppliesLayersInOrder
// ---------------------------------------------------------------------------

func TestIngestAppliesLayersInOrder(t *testing.T) {
	requireApplyCapable(t)
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	store := newTestStore(t, src)
	tree := t.TempDir()

	// Pull through the source so the ordered layer list is the one the store
	// actually applies, then apply it.
	_, layers, err := store.source.pull(context.Background(), mustRef(t, "fixture.test/ordered:1"))
	if err != nil {
		t.Fatalf("pull: %v", err)
	}
	if err := store.applyLayers(context.Background(), tree, layers); err != nil {
		t.Fatalf("applyLayers: %v", err)
	}

	if got := readFile(t, filepath.Join(tree, "shared.txt")); got != "03" {
		t.Errorf("shared.txt = %q, want %q: layers were not applied in manifest order", got, "03")
	}
	for _, want := range []string{"layer1/only.txt", "layer2/only.txt", "layer3/only.txt"} {
		if _, err := os.Lstat(filepath.Join(tree, want)); err != nil {
			t.Errorf("%s missing after apply: %v", want, err)
		}
	}
	if got, want := src.applyOrder(), "1,2,3"; got != want {
		t.Errorf("layer apply order = %s, want %s", got, want)
	}
	if n := src.layerFetchCount(); n != 3 {
		t.Errorf("layers applied = %d, want 3", n)
	}
}

// ---------------------------------------------------------------------------
// TestIngestProducesARawExt4Image
// ---------------------------------------------------------------------------

func TestIngestProducesARawExt4Image(t *testing.T) {
	requireApplyCapable(t)
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	store := newTestStore(t, src)

	art, err := store.Materialize(context.Background(), mustRef(t, "fixture.test/raw:1"))
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if art.ImagePath == "" {
		t.Fatal("ImagePath is empty: no ext4 artifact was produced")
	}

	f, err := os.Open(art.ImagePath)
	if err != nil {
		t.Fatalf("open artifact: %v", err)
	}
	defer f.Close()

	// ext4 magic 0xEF53 lives at offset 0x38 of the superblock, which begins at
	// byte 1024.
	sb := make([]byte, 1024)
	if _, err := f.ReadAt(sb, 1024); err != nil {
		t.Fatalf("read superblock: %v", err)
	}
	if got := uint16(sb[0x38]) | uint16(sb[0x39])<<8; got != 0xEF53 {
		t.Errorf("ext4 magic = %#04x at 1024+0x38, want 0xEF53: not an ext4 filesystem", got)
	}

	// The partitioned-image guard: a raw filesystem must not carry an MBR
	// (0x55 0xAA at offsets 510/511). A partitioned image boots to a prompt and
	// mounts nothing, because the kernel's root= points at the disk, not p1.
	mbr := make([]byte, 512)
	if _, err := f.ReadAt(mbr, 0); err != nil {
		t.Fatalf("read first sector: %v", err)
	}
	if mbr[510] == 0x55 && mbr[511] == 0xAA {
		t.Error("artifact carries an MBR signature (0x55AA at offset 510): it is a partitioned " +
			"image, not a raw filesystem")
	}
}

// ---------------------------------------------------------------------------
// TestIngestCachesByRef
// ---------------------------------------------------------------------------

func TestIngestCachesByRef(t *testing.T) {
	requireApplyCapable(t)
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	store := newTestStore(t, src)
	ref := mustRef(t, "fixture.test/cached:1")

	first, err := store.Materialize(context.Background(), ref)
	if err != nil {
		t.Fatalf("first Materialize: %v", err)
	}
	pulls, applies := src.pullCount(), src.layerFetchCount()
	if pulls == 0 || applies == 0 {
		t.Fatalf("first Materialize did nothing (pulls=%d applies=%d); the cache test would prove nothing", pulls, applies)
	}

	second, err := store.Materialize(context.Background(), ref)
	if err != nil {
		t.Fatalf("second Materialize: %v", err)
	}
	if got := src.pullCount(); got != pulls {
		t.Errorf("pull count = %d after repeat, want %d: the second call re-pulled", got, pulls)
	}
	if got := src.layerFetchCount(); got != applies {
		t.Errorf("layer apply count = %d after repeat, want %d: the second call re-applied layers", got, applies)
	}
	if second.ImagePath != first.ImagePath {
		t.Errorf("second artifact = %q, want cached %q", second.ImagePath, first.ImagePath)
	}

	// A different ref must NOT be served from the first entry: this is what
	// separates "cached by ref" from "cached, full stop".
	if _, err := store.Materialize(context.Background(), mustRef(t, "fixture.test/cached:2")); err != nil {
		t.Fatalf("Materialize(other): %v", err)
	}
	if got := src.pullCount(); got <= pulls {
		t.Errorf("pull count = %d after a different ref, want > %d: the cache is not keyed by ref", got, pulls)
	}
}

// ---------------------------------------------------------------------------
// TestCloneUsesReflink
// ---------------------------------------------------------------------------

func TestCloneUsesReflink(t *testing.T) {
	root := reflinkTempDir(t)
	requireReflink(t, root)

	var mu sync.Mutex
	var argv [][]string
	c := NewCloner(func(_ context.Context, name string, args ...string) error {
		mu.Lock()
		defer mu.Unlock()
		argv = append(argv, append([]string{name}, args...))
		return nil
	})

	src := filepath.Join(root, "base.ext4")
	if err := os.WriteFile(src, make([]byte, 64<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(root, "clone.ext4")

	if err := c.clone(context.Background(), src, dst); err != nil {
		t.Fatalf("clone: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(argv) != 1 {
		t.Fatalf("cp invocations = %d, want 1", len(argv))
	}
	want := []string{"cp", "--reflink=always", src, dst}
	if !equalStrings(argv[0], want) {
		t.Errorf("cp argv = %q, want %q: --reflink=always must be passed", argv[0], want)
	}
}

// TestCloneSurfacesNonReflinkFilesystemAsNamedError drives the failure path: cp
// reports the kernel's "Operation not supported" and the clone must surface
// ErrReflinkUnsupported rather than quietly copying the artifact.
func TestCloneSurfacesNonReflinkFilesystemAsNamedError(t *testing.T) {
	root := reflinkTempDir(t)
	c := NewCloner(func(_ context.Context, name string, args ...string) error {
		return &commandError{
			name:   name,
			args:   args,
			stderr: "cp: failed to clone '" + args[len(args)-1] + "': Operation not supported",
			err:    errFakeExit1,
		}
	})

	src := filepath.Join(root, "base.ext4")
	if err := os.WriteFile(src, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(root, "clone.ext4")

	err := c.clone(context.Background(), src, dst)
	if !errorsIsReflink(err) {
		t.Fatalf("clone on a non-reflink filesystem = %v, want ErrReflinkUnsupported "+
			"(a reflink-capable filesystem is required; a silent full copy is not acceptable)", err)
	}
	if _, statErr := os.Stat(dst); statErr == nil {
		t.Error("a file exists at the destination after a failed reflink: a fallback copy was written")
	}
}

// ---------------------------------------------------------------------------
// TestArtifactCarriesTheImageConfig
// ---------------------------------------------------------------------------

func TestArtifactCarriesTheImageConfig(t *testing.T) {
	requireApplyCapable(t)
	want := representableUser(t, fixtureImageConfig())
	src := newFixtureSource(t, fixtureLayers(), want)
	store := newTestStore(t, src)

	art, err := store.Materialize(context.Background(), mustRef(t, "fixture.test/configured:1"))
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	got := art.ImageConfig
	if got.User != want.User {
		t.Errorf("ImageConfig.User = %q, want %q", got.User, want.User)
	}
	if got.WorkingDir != want.WorkingDir {
		t.Errorf("ImageConfig.WorkingDir = %q, want %q", got.WorkingDir, want.WorkingDir)
	}
	if !equalStrings(got.Env, want.Env) {
		t.Errorf("ImageConfig.Env = %q, want %q", got.Env, want.Env)
	}
	if !equalStrings(got.Entrypoint, want.Entrypoint) {
		t.Errorf("ImageConfig.Entrypoint = %q, want %q", got.Entrypoint, want.Entrypoint)
	}
	if !equalStrings(got.Cmd, want.Cmd) {
		t.Errorf("ImageConfig.Cmd = %q, want %q", got.Cmd, want.Cmd)
	}
	if err := got.Validate(); err != nil {
		t.Errorf("carried ImageConfig does not validate: %v", err)
	}
	// The config must survive the cache with its content intact, and must not
	// be an alias of the store's own storage.
	if len(got.Env) == 0 {
		t.Fatal("carried ImageConfig has no Env; cannot check aliasing")
	}
	got.Env[0] = "MUTATED=1"
	again, err := store.Materialize(context.Background(), mustRef(t, "fixture.test/configured:1"))
	if err != nil {
		t.Fatalf("second Materialize: %v", err)
	}
	if len(again.ImageConfig.Env) > 0 && again.ImageConfig.Env[0] == "MUTATED=1" {
		t.Error("mutating a returned Env changed the cached config: it is aliased, not copied")
	}
}

// ---------------------------------------------------------------------------
// Device entries are refused, not dropped
// ---------------------------------------------------------------------------

// TestIngestRefusesDeviceEntriesInOrOutOfAUserNamespace replaces the old
// "report the silent drop" contract.
//
// containerd/v2@v2.1.4 pkg/archive/tar_unix.go:99-107 drops block and char
// entries WITHOUT AN ERROR when userns.RunningInUserNS() is true. The store used
// to report that drop (Artifact.DroppedDevices) and let the build succeed, which
// left an image silently differing from its manifest. The decided behaviour is a
// refusal in BOTH cases: an image that carries a device node is not acceptable,
// and which namespace the host happens to be in is not the image's business.
//
// The predicate is injected at the store, so the userns case is forced without
// being in one. Whether containerd itself can mknod the node is environment
// dependent (it cannot here: Safari/SELinux refuse mknod, which is why the
// refusal is asserted on the finished tree in privileged_metadata_test.go too);
// this test pins that a device ENTRY never yields a successful Materialize.
//
// THE MUTATION IT CATCHES: restore the "record a drop and carry on" filter in
// applyLayers, or drop the StripPrivilegedMetadata call from build. Either way
// Materialize returns nil error for a device layer and this test reddens.
func TestIngestRefusesDeviceEntriesInOrOutOfAUserNamespace(t *testing.T) {
	for _, inUserNS := range []bool{true, false} {
		name := "outside a user namespace"
		if inUserNS {
			name = "in a user namespace"
		}
		t.Run(name, func(t *testing.T) {
			requireApplyCapable(t)
			src := newFixtureSource(t, [][]tarEntry{deviceLayer(t)}, representableUser(t, fixtureImageConfig()))
			store := newTestStore(t, src)
			store.runInUserNS = func() bool { return inUserNS }

			art, err := store.Materialize(context.Background(), mustRef(t, "fixture.test/devices:1"))
			if err == nil {
				t.Fatalf("Materialize of a layer with a char device = nil error, want a refusal; "+
					"the artifact %+v would be cached and booted by every sandbox from that ref", art)
			}
			if !errors.Is(err, ErrDeviceNodeInImage) {
				t.Fatalf("error = %v, want it to wrap ErrDeviceNodeInImage so a caller can tell "+
					"a refused image from a registry or mkfs failure", err)
			}
			if art.ImagePath != "" {
				t.Errorf("refused build returned ImagePath %q; a refused artifact must not be "+
					"handed out", art.ImagePath)
			}
		})
	}
}

// deviceLayer builds a layer containing a char device node (a copy of a
// typical image's /dev/null) plus an ordinary file.
//
// The device entry is what archive.Apply's skipFile (tar_unix.go:99-107)
// targets: it is only created outside a user namespace, because creating a
// device node needs CAP_MKNOD.
func deviceLayer(t *testing.T) []tarEntry {
	t.Helper()
	return []tarEntry{
		{name: "dev/", mode: 0o755},
		{name: "etc/", mode: 0o755},
		{name: "etc/hostname", mode: 0o644, body: "dev"},
		// char device 1:3 (null). Typeflag/Devmajor/Devminor are carried by
		// buildTar from these fields.
		{name: "dev/null", mode: 0o666, typeflag: tar.TypeChar, devMajor: 1, devMinor: 3},
	}
}

// TestStoreDefaultsTheUserNSPredicate pins that production wires the REAL
// predicate: a nil default would turn the silent drop back into a silent drop.
func TestStoreDefaultsTheUserNSPredicate(t *testing.T) {
	store := newTestStore(t, newFixtureSource(t, fixtureLayers(), fixtureImageConfig()))
	if store.runInUserNS == nil {
		t.Fatal("runInUserNS is nil; New must default it to userns.RunningInUserNS")
	}
}

// representableUser is the User to give a fixture whose test is NOT about
// ownership: the configured one when this environment can chown to it, and
// root otherwise. A user namespace with one subuid/subgid range maps only 0:0,
// so a fixture that insists on 1000:42 would fail on the environment rather
// than on the pipeline under test. Ownership itself is asserted by
// TestDefaultWorkingDirectoryIsOwnedByTheImageUser, which returns to the
// configured value when the ids are representable.
func representableUser(t *testing.T, cfg domain.ImageConfig) domain.ImageConfig {
	t.Helper()
	uid, gid, err := cfg.UserIDs(domain.DefaultUserGroupPolicy)
	if err != nil {
		t.Fatalf("UserIDs: %v", err)
	}
	if !canChownTo(int(uid), int(gid)) {
		cfg.User = ""
	}
	return cfg
}

// ---------------------------------------------------------------------------
// The default working directory
//
// The HTTP layer advertises cwd "/vercel/sandbox" as this backend's session
// default (internal/adapters/httpapi/handlers_sandbox.go:33) and the SDK sends
// it for a command that names no cwd. That path comes from nowhere in the OCI
// spec, so an arbitrary image does not have it and the guest would fail the
// SDK's default exec with ENOENT. The artifact therefore OPENS it during
// ingest.
//
// The fake cannot catch a regression here: it ignores cwd entirely, so the live
// conformance run passes 8/8 while a real sandbox would refuse the command.
// ---------------------------------------------------------------------------

func TestArtifactContainsTheDefaultWorkingDirectory(t *testing.T) {
	requireApplyCapable(t)
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	store := newTestStore(t, src)

	art, err := store.Materialize(context.Background(), mustRef(t, "fixture.test/cwd:1"))
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	// Asserted ON THE BUILT IMAGE, not the staging tree: debugfs reads the ext4
	// artifact's directory entries without mounting it, so this proves the
	// directory survived mkfs.ext4 -d rather than only existing beforehand.
	// The built image is ImagePath: the ext4 packed from the OCI image (vdb).
	assertInImage(t, art.ImagePath, InGuestWorkingDir)
}

func TestDefaultWorkingDirectoryIsOwnedByTheImageUser(t *testing.T) {
	cases := []struct {
		name    string
		user    string
		policy  domain.UserGroupPolicy
		wantUID uint32
		wantGID uint32
	}{
		{name: "image declares uid:gid", user: "1000:42", policy: domain.GIDRoot, wantUID: 1000, wantGID: 42},
		{name: "image declares uid only, default policy", user: "1000", policy: domain.GIDRoot, wantUID: 1000, wantGID: 0},
		{name: "image declares uid only, from-uid policy", user: "1000", policy: domain.GIDFromUID, wantUID: 1000, wantGID: 1000},
		{name: "image declares no user", user: "", policy: domain.GIDRoot, wantUID: 0, wantGID: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireApplyCapable(t)
			cfg := fixtureImageConfig()
			cfg.User = tc.user

			// The resolution the pipeline uses, asserted regardless of which ids
			// this sandbox can represent. This is domain.ImageConfig.UserIDs —
			// the very call the container spec makes (kata/payloads.go:425), so
			// directory owner and process user cannot drift apart.
			gotUID, gotGID, err := cfg.UserIDs(tc.policy)
			if err != nil {
				t.Fatalf("UserIDs(%v): %v", tc.policy, err)
			}
			if gotUID != tc.wantUID || gotGID != tc.wantGID {
				t.Fatalf("UserIDs(%v) = %d:%d, want %d:%d", tc.policy, gotUID, gotGID, tc.wantUID, tc.wantGID)
			}

			// A user namespace with a single subuid/subgid range maps only
			// 0:0, so chown to another id fails EINVAL here. That is the test
			// environment, not the pipeline: assert the ids we CAN represent.
			if !canChownTo(int(tc.wantUID), int(tc.wantGID)) {
				t.Skipf("this environment cannot represent %d:%d (narrow subuid/subgid "+
					"mapping); the resolution is asserted above via the same UserIDs call "+
					"the spec builder uses", tc.wantUID, tc.wantGID)
			}

			src := newFixtureSource(t, fixtureLayers(), cfg)
			store := newTestStoreWithPolicy(t, src, tc.policy)

			art, err := store.Materialize(context.Background(), mustRef(t, "fixture.test/owner:1"))
			if err != nil {
				t.Fatalf("Materialize: %v", err)
			}

			uid, gid := inImageOwner(t, art.ImagePath, InGuestWorkingDir)
			if uid != tc.wantUID || gid != tc.wantGID {
				t.Errorf("%s owned by %d:%d in the image, want %d:%d under policy %v",
					InGuestWorkingDir, uid, gid, tc.wantUID, tc.wantGID, tc.policy)
			}
		})
	}
}

func TestIngestIsIdempotentForTheDefaultWorkingDirectory(t *testing.T) {
	requireApplyCapable(t)
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	store := newTestStore(t, src)
	ref := mustRef(t, "fixture.test/idempotent:1")

	first, err := store.Materialize(context.Background(), ref)
	if err != nil {
		t.Fatalf("first Materialize: %v", err)
	}
	second, err := store.Materialize(context.Background(), ref)
	if err != nil {
		t.Fatalf("second Materialize: %v", err)
	}
	if first.ImagePath != second.ImagePath {
		t.Fatalf("second Materialize rebuilt the artifact (%q != %q); the cache did not hold",
			second.ImagePath, first.ImagePath)
	}
	// Present exactly once: debugfs's stat shows one directory entry, and a
	// duplicate creation would have failed the ingest above with EEXIST.
	assertInImage(t, second.ImagePath, InGuestWorkingDir)
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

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

func mustRef(t *testing.T, s string) domain.ImageRef {
	t.Helper()
	ref, err := domain.ParseImageRef(s)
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
