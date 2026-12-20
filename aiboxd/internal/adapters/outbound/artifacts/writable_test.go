package artifacts

import (
	"aiboxd/internal/domain/sandbox"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// This slice's white-box tests are split by BEHAVIOUR, not by source file: each
// file below is named for the behaviour it asserts.
// The materialisation tests drive the store through package-private helpers
// (newTestStore, newFixtureSource, layerBlob, applyLayers) and assert the exact
// on-disk layout, including the mknod/chown paths that cannot be reached from
// an exported API.
// They are grouped by behaviour, not by source file.

// ==== from artifacts_test.go ====
// ---------------------------------------------------------------------------
// Fixtures
//
// Layers are built in-process with archive/tar, so no test needs a registry or
// the network. The demo drives the same pipeline from a directory of tars
// (demo/cmd/ingest/main.go:103-104, applyFromDir :169-222); these fixtures are
// that shape: an ordered list of layer tars applied in sequence.
// ---------------------------------------------------------------------------

// The store binds the host kernel/rootfs paths, and the per-sandbox writable is minted by Writable and removed by Discard.

// TestArtifactsRejectsAnEmptyKernel pins the first half of the startup contract
// at the store rather than at the flags.
//
// -kernel is validated by cmd/aiboxd's requireAsset and must then be BOUND to
// the store, because the store is what reports the host paths the runtime boots
// from (sandbox.Artifact.KernelPath). A store constructed with no kernel would
// hand out KernelPath: "" and the first create would fail inside the VMM spec
// ("no kernel path") instead of at startup, where the flag that caused it is
// still in scope.
func TestArtifactsRejectsAnEmptyKernel(t *testing.T) {
	_, err := New(Config{
		Root:            reflinkTempDir(t),
		GuestRootFSPath: testGuestRootFSPath,
	})
	if err == nil {
		t.Fatal("New with an empty KernelPath = nil error, want a rejection naming the field")
	}
	if !strings.Contains(err.Error(), "KernelPath") {
		t.Errorf("error %q does not name KernelPath; the operator has to know which field to fill", err)
	}
}

// TestArtifactsRejectsAnEmptyGuestRootFS is the other half: -rootfs is vda, and
// a store that cannot name it would either leave the rootfs empty (rejected by
// the runtime) or substitute the image (break 2).
func TestArtifactsRejectsAnEmptyGuestRootFS(t *testing.T) {
	_, err := New(Config{
		Root:       reflinkTempDir(t),
		KernelPath: testKernelPath,
	})
	if err == nil {
		t.Fatal("New with an empty GuestRootFSPath = nil error, want a rejection naming the field")
	}
	if !strings.Contains(err.Error(), "GuestRootFSPath") {
		t.Errorf("error %q does not name GuestRootFSPath", err)
	}
}

// TestArtifactSeparatesTheGuestRootFSFromTheImage pins the meaning of the two
// paths on the cached artifact.
//
// sandbox.Artifact.RootFSPath is the guest OS (vda) and ImagePath is the ext4
// built from the OCI image (the vdb clone source). They were the same field
// before, with the image in it.
func TestArtifactSeparatesTheGuestRootFSFromTheImage(t *testing.T) {
	requireApplyCapable(t)
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	store := newTestStore(t, src)

	art, err := store.Materialize(context.Background(), mustRef(t, "registry.test/team/app:1"))
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	if art.KernelPath != testKernelPath {
		t.Errorf("KernelPath = %q, want the configured -kernel %q", art.KernelPath, testKernelPath)
	}
	if art.RootFSPath != testGuestRootFSPath {
		t.Errorf("RootFSPath = %q, want the configured -rootfs %q: vda is the guest OS",
			art.RootFSPath, testGuestRootFSPath)
	}
	if art.ImagePath == "" {
		t.Fatal("ImagePath is empty: the per-sandbox writable is cloned from it")
	}
	if art.ImagePath == art.RootFSPath {
		t.Fatalf("ImagePath == RootFSPath (%q): the image must not be the guest rootfs", art.ImagePath)
	}
	if !strings.HasSuffix(art.ImagePath, "rootfs.ext4") {
		t.Errorf("ImagePath = %q, want the packed ext4 inside the artifact dir", art.ImagePath)
	}
	// The ext4 is real, and it is the packed tree, not a name.
	if _, err := os.Stat(art.ImagePath); err != nil {
		t.Errorf("ImagePath %q does not exist: %v", art.ImagePath, err)
	}
	// The writable is NOT minted here: Materialize is cached per ref and its
	// result is shared, so a per-sandbox path in it would be one path for every
	// sandbox.
	if art.WritablePath != "" {
		t.Errorf("WritablePath = %q from Materialize, want \"\": it is per-sandbox and "+
			"must come from Writable", art.WritablePath)
	}
}

// TestWritableIsPerSandbox is break 3, and the assertion the whole feature exists
// for.
//
// One cached artifact serves every sandbox from the image, so the writable
// cannot be minted in Materialize. Without Writable, BootSpec.WritablePath was
// always "" and every sandbox booted with no vdb — and the guest mounts vdb as
// the container rootfs (internal/adapters/outbound/runtime/kata/payload/payload_container.go:28 ContainerStorage).
func TestWritableIsPerSandbox(t *testing.T) {
	requireApplyCapable(t)
	root := reflinkTempDir(t)
	requireReflink(t, root)

	var mu sync.Mutex
	var argv [][]string
	// The runner seam: cp is asserted, not executed, so the argv is evidence
	// even on a filesystem that cannot reflink.
	src := newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig()))
	store, err := New(Config{
		Root:            root,
		KernelPath:      testKernelPath,
		GuestRootFSPath: testGuestRootFSPath,
		Source:          src,
		Run: func(_ context.Context, name string, args ...string) error {
			mu.Lock()
			defer mu.Unlock()
			argv = append(argv, append([]string{name}, args...))
			return nil
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ref := mustRef(t, "registry.test/team/app:1")
	art, err := store.Materialize(context.Background(), ref)
	if err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	first, err := store.Writable(context.Background(), art, "sb-1")
	if err != nil {
		t.Fatalf("Writable(sb-1): %v", err)
	}
	second, err := store.Writable(context.Background(), art, "sb-2")
	if err != nil {
		t.Fatalf("Writable(sb-2): %v", err)
	}

	if first.WritablePath == "" || second.WritablePath == "" {
		t.Fatalf("writable paths = %q / %q, both must be non-empty",
			first.WritablePath, second.WritablePath)
	}
	if first.WritablePath == second.WritablePath {
		t.Fatalf("both sandboxes got %q: one writable for every sandbox is the "+
			"shared-image defect wearing a per-sandbox name", first.WritablePath)
	}
	for _, p := range []string{first.WritablePath, second.WritablePath} {
		if filepath.Base(p) != "artifact.ext4" {
			t.Errorf("writable %q is not an artifact.ext4 under its sandbox directory", p)
		}
	}
	// The clone is per sandbox and the OTHER fields survive the call: the
	// returned artifact is what create.go boots from.
	if first.RootFSPath != art.RootFSPath || first.ImagePath != art.ImagePath || first.KernelPath != art.KernelPath {
		t.Errorf("Writable changed the boot paths: got %+v, want the input's %+v",
			first, art)
	}

	mu.Lock()
	got := append([][]string(nil), argv...)
	mu.Unlock()

	// mkfs for the image, then one cp per writable.
	var cps [][]string
	for _, a := range got {
		if a[0] == "cp" {
			cps = append(cps, a)
		}
	}
	if len(cps) != 2 {
		t.Fatalf("cp invocations = %d (%v), want one per sandbox", len(cps), got)
	}
	for i, want := range []string{first.WritablePath, second.WritablePath} {
		argv := cps[i]
		if len(argv) != 4 || argv[1] != "--reflink=always" {
			t.Errorf("cp argv = %q, want cp --reflink=always <image> <clone>: a full copy "+
				"per sandbox is not an acceptable fallback", argv)
			continue
		}
		if argv[2] != art.ImagePath {
			t.Errorf("cp source = %q, want the image %q", argv[2], art.ImagePath)
		}
		if argv[3] != want {
			t.Errorf("cp destination = %q, want %q", argv[3], want)
		}
	}
}

// TestDiscardRemovesTheSandboxWritable: the clone is a real file under
// <root>/<sandboxID>/ and Release is per-ref, so nothing else can remove it.
// Discard must, and must be safe when there is nothing to remove.
func TestDiscardRemovesTheSandboxWritable(t *testing.T) {
	root := reflinkTempDir(t)
	var cpDst string
	store, err := New(Config{
		Root:            root,
		KernelPath:      testKernelPath,
		GuestRootFSPath: testGuestRootFSPath,
		Source:          newFixtureSource(t, fixtureLayers(), representableUser(t, fixtureImageConfig())),
		Run: func(_ context.Context, name string, args ...string) error {
			if name != "cp" {
				return nil // mkfs is not under test
			}
			// Emulate cp: write a small file at the destination.
			cpDst = args[len(args)-1]
			if err := os.MkdirAll(filepath.Dir(cpDst), 0o755); err != nil {
				return err
			}
			return os.WriteFile(cpDst, []byte("clone"), 0o644)
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	art := sandbox.Artifact{Ref: mustRef(t, "registry.test/team/app:1"), ImagePath: "/x/rootfs.ext4"}
	got, err := store.Writable(context.Background(), art, "sb-9")
	if err != nil {
		t.Fatalf("Writable: %v", err)
	}
	if info, err := os.Stat(got.WritablePath); err != nil || info.IsDir() {
		t.Fatalf("precondition: %q is not a file: %v", got.WritablePath, err)
	}

	if err := store.Discard(context.Background(), "sb-9"); err != nil {
		t.Fatalf("Discard: %v", err)
	}
	if _, err := os.Stat(got.WritablePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("writable %q still exists after Discard (err=%v): the clone leaks ~64 MiB "+
			"per sandbox", got.WritablePath, err)
	}
	// Safe when nothing was created.
	if err := store.Discard(context.Background(), "sb-never-created"); err != nil {
		t.Fatalf("Discard of an unknown sandbox = %v, want nil", err)
	}
	// And idempotent.
	if err := store.Discard(context.Background(), "sb-9"); err != nil {
		t.Fatalf("second Discard = %v, want nil", err)
	}
}
