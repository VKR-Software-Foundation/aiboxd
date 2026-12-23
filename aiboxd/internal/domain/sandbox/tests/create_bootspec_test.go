package tests

import (
	"aiboxd/internal/shared/image"
	"context"
	"errors"
	"path/filepath"
	"testing"

	"aiboxd/internal/domain/sandbox"
)

// bootSpecStore is a sandbox.ArtifactStore whose three paths are DISTINGUISHABLE,
// because the defect these tests pin is entirely about which one goes where.
//
// fake.ArtifactStore cannot show it: it returns a kernel, a rootfs and a
// writable from Materialize, so the create use case's shape is exercised against a store
// that supplies what the real one refuses to (a per-sandbox writable, minted in
// the cached per-ref call). The real store has to mint it in a separate call,
// and that call did not exist — so this store has to model the split, not the
// convenience.
type bootSpecStore struct {
	// kernelPath and guestRootFSPath are the deployment assets: -kernel and
	// -rootfs, fixed for the process.
	kernelPath      string
	guestRootFSPath string
	// imagePath is the ext4 built from the OCI image: the clone SOURCE.
	imagePath string

	materialized int
	// writables maps the sandbox id each Writable was asked for to the path it
	// minted, so the test can show the mint is per sandbox.
	writables map[string]string
}

func (s *bootSpecStore) Materialize(_ context.Context, ref image.ImageRef) (sandbox.Artifact, error) {
	s.materialized++
	return sandbox.Artifact{
		Ref:        ref,
		KernelPath: s.kernelPath,
		// The guest rootfs is vda; the image is NOT it.
		RootFSPath: s.guestRootFSPath,
		ImagePath:  s.imagePath,
	}, nil
}

func (s *bootSpecStore) Writable(_ context.Context, art sandbox.Artifact, sandboxID string) (sandbox.Artifact, error) {
	if s.writables == nil {
		s.writables = map[string]string{}
	}
	// Mirrors the real store: the clone lives beside the image, named after the
	// sandbox, and is a SEPARATE file from the image it was cloned from.
	p := filepath.Join(filepath.Dir(art.ImagePath), sandboxID, "artifact.ext4")
	s.writables[sandboxID] = p
	art.WritablePath = p
	return art, nil
}

func (s *bootSpecStore) Discard(context.Context, string) error { return nil }

func (s *bootSpecStore) Purge(context.Context, string) error { return nil }

func (s *bootSpecStore) Release(context.Context, image.ImageRef) error { return nil }

// The snapshot/resume verbs are not what this double is about: create never
// calls them.
func (s *bootSpecStore) Preserve(context.Context, string) (int64, error) { return 0, nil }

func (s *bootSpecStore) Reopen(_ context.Context, art sandbox.Artifact, sandboxID string) (sandbox.Artifact, error) {
	p := filepath.Join(filepath.Dir(art.ImagePath), sandboxID, "artifact.ext4")
	art.WritablePath = p
	return art, nil
}

func (s *bootSpecStore) ClonePreserved(_ context.Context, art sandbox.Artifact, sourceSandboxID, destSandboxID string) (sandbox.Artifact, error) {
	return art, nil
}

func (s *bootSpecStore) DiscardWritable(context.Context, string) error { return nil }

func (s *bootSpecStore) SweepTransient(context.Context, []string, []string) (int, error) {
	return 0, nil
}

var _ sandbox.ArtifactStore = (*bootSpecStore)(nil)

// newBootSpecHarness wires the use case against a bootSpecStore with the
// deployment assets named the way `-kernel` / `-rootfs` name them.
func newBootSpecHarness() (*support, *bootSpecStore) {
	h := newSupport()
	h.artifacts = nil // unused; the store below is the one under test
	store := &bootSpecStore{
		kernelPath:      "/opt/kata/vmlinux.container",
		guestRootFSPath: "/opt/kata/p1.erofs",
		imagePath:       "/var/cache/aiboxd/alpine_3.20/rootfs.ext4",
	}
	deps := h.deps()
	deps.Artifacts = store
	h.uc = sandbox.NewCreateSandbox(deps)
	return h, store
}

// TestBootSpecCarriesTheKernelAndTheGuestRootFS is break 1: the assets are
// validated at startup (-kernel, -rootfs) and must reach the VMM.
//
// Before this, the store reported KernelPath: "" on purpose (an OCI image has no
// kernel blob) and the create use case copied that empty string into sandbox.BootSpec, so the first
// create after a successful registry pull died with
// "firecracker: invalid boot spec: no kernel path" — validation in
// firecracker/config/errors.go that the startup side had already promised would pass.
func TestBootSpecCarriesTheKernelAndTheGuestRootFS(t *testing.T) {
	h, store := newBootSpecHarness()

	if _, err := h.creater().CreateSandbox(context.Background(), validCreateCommand()); err != nil {
		t.Fatalf("sandbox.CreateSandbox: %v", err)
	}

	specs := h.runtime.Specs()
	if len(specs) != 1 {
		t.Fatalf("boot specs = %d, want 1", len(specs))
	}
	spec := specs[0]
	if spec.KernelPath == "" {
		t.Fatal("sandbox.BootSpec.KernelPath is empty: the runtime rejects this with " +
			"\"no kernel path\" (the validate func in firecracker/config/errors.go:37), which is the observed create failure")
	}
	if spec.KernelPath != store.kernelPath {
		t.Errorf("sandbox.BootSpec.KernelPath = %q, want the artifact store's -kernel asset %q",
			spec.KernelPath, store.kernelPath)
	}
	if spec.RootFSPath != store.guestRootFSPath {
		t.Errorf("sandbox.BootSpec.RootFSPath = %q, want the kata guest rootfs %q (-rootfs)",
			spec.RootFSPath, store.guestRootFSPath)
	}
}

// TestBootSpecDoesNotUseTheImageAsTheRootFS is break 2, and it is the assertion
// that pins it.
//
// vda is the kata guest rootfs (p1.erofs from -rootfs) and vdb is the ext4
// packed from the OCI image (the drives block of run.sh's fc.json: vda is
// /rootfs.erofs, vdb is /artifact.ext4). The create use case used to put the IMAGE on
// vda and leave vdb empty, so the guest would have been asked to boot the
// container's filesystem: no kernel modules, no init, no systemd.
//
// The statement is deliberately two-sided. "The image is not the rootfs" alone
// would also pass with an empty WritablePath, which is exactly the state that
// made this invisible; so the image must appear AS the writable.
func TestBootSpecDoesNotUseTheImageAsTheRootFS(t *testing.T) {
	h, store := newBootSpecHarness()

	if _, err := h.creater().CreateSandbox(context.Background(), validCreateCommand()); err != nil {
		t.Fatalf("sandbox.CreateSandbox: %v", err)
	}

	spec := h.runtime.Specs()[0]
	if spec.RootFSPath == store.imagePath {
		t.Fatalf("sandbox.BootSpec.RootFSPath = %q is the ext4 built from the OCI image; "+
			"that is the container's filesystem, not the guest OS. vda must be the "+
			"kata guest rootfs (%q) and the image belongs on vdb", spec.RootFSPath, store.guestRootFSPath)
	}
	if spec.WritablePath == "" {
		t.Fatal("sandbox.BootSpec.WritablePath is empty: no vdb, so the guest has no writable " +
			"disk to mount as the container rootfs")
	}
	if spec.WritablePath == spec.RootFSPath {
		t.Fatalf("sandbox.BootSpec.WritablePath == RootFSPath (%q); vdb is opened read-write and "+
			"would write into the shared guest image", spec.WritablePath)
	}
	wantDir := filepath.Join(filepath.Dir(store.imagePath), "sb-1")
	if got := filepath.Dir(spec.WritablePath); got != wantDir {
		t.Errorf("sandbox.BootSpec.WritablePath = %q, want a per-sandbox clone under %q",
			spec.WritablePath, wantDir)
	}
	if _, ok := store.writables["sb-1"]; !ok {
		t.Fatalf("the store was never asked for a writable for sb-1; minted: %v", store.writables)
	}
}

// TestCreateFailsWhenWritableFails: minting the writable is part of creation, so
// a failure rung the same compensation as a failed Materialize — the existing
// seed records it, nothing new is invented. The sandbox must be Failed, the
// cause preserved, and nothing must have booted.
func TestCreateFailsWhenWritableFails(t *testing.T) {
	h, store := newBootSpecHarness()
	boom := errors.New("no space for the clone")
	deps := h.deps()
	deps.Artifacts = &failingWritable{bootSpecStore: store, err: boom}
	h.uc = sandbox.NewCreateSandbox(deps)

	sb, err := h.creater().CreateSandbox(context.Background(), validCreateCommand())
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want errors.Is(_, boom)", err)
	}
	if sb == nil || sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}
	for _, call := range h.calls() {
		if call == "runtime.Boot" {
			t.Fatalf("a sandbox with no writable was booted anyway: %v", h.calls())
		}
	}
}

// failingWritable wraps bootSpecStore so only Writable fails.
type failingWritable struct {
	*bootSpecStore
	err error
}

func (f *failingWritable) Writable(context.Context, sandbox.Artifact, string) (sandbox.Artifact, error) {
	return sandbox.Artifact{}, f.err
}
