package app

import (
	"context"
	"testing"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// imageConfigStore is a ports.ArtifactStore that reports a declared image
// config, which the in-memory fake cannot: fake.NewArtifactStore echoes paths
// and leaves ImageConfig zero, so a GuestSpec built from it could not tell a
// filled config from a dropped one.
type imageConfigStore struct {
	cfg domain.ImageConfig
	// images records the ref each Materialize was asked for, so the test can
	// show that the config came from the artifact for THIS sandbox.
	images []domain.ImageRef
}

func (s *imageConfigStore) Materialize(_ context.Context, ref domain.ImageRef) (ports.Artifact, error) {
	s.images = append(s.images, ref)
	return ports.Artifact{
		Ref:         ref,
		KernelPath:  "/fake/vmlinux",
		RootFSPath:  "/fake/rootfs.erofs",
		ImagePath:   "/fake/image.ext4",
		ImageConfig: s.cfg,
	}, nil
}

// Writable mirrors the production store's split: Materialize reports no
// writable, this mints the per-sandbox one.
func (s *imageConfigStore) Writable(_ context.Context, art ports.Artifact, sandboxID string) (ports.Artifact, error) {
	art.WritablePath = "/fake/writables/" + sandboxID + "/artifact.ext4"
	return art, nil
}

func (s *imageConfigStore) Discard(context.Context, string) error { return nil }

func (s *imageConfigStore) Release(context.Context, domain.ImageRef) error { return nil }

// The snapshot/resume verbs are not what this double is about: create never
// calls them, and a refusal would be noise.
func (s *imageConfigStore) Preserve(context.Context, string) (int64, error) { return 0, nil }

func (s *imageConfigStore) Reopen(_ context.Context, art ports.Artifact, sandboxID string) (ports.Artifact, error) {
	art.WritablePath = "/fake/writables/" + sandboxID + "/artifact.ext4"
	return art, nil
}

func (s *imageConfigStore) DiscardWritable(context.Context, string) error { return nil }

func (s *imageConfigStore) SweepTransient(context.Context, []string, []string) (int, error) {
	return 0, nil
}

var _ ports.ArtifactStore = (*imageConfigStore)(nil)

// TestCreateThreadsTheImageConfigIntoTheGuestSpec is the hop test for the image
// config.
//
// ports.Artifact carries the config blob an image declares, and the container
// spec's uid/gid policy has nothing to act on unless the config reaches
// ports.GuestSpec. The missing hop this guards was real: app.create called
// Agent.Provision with a GuestSpec carrying no ImageConfig, so -gid-policy was
// parsed, validated and then passed nowhere.
//
// It asserts on the GuestSpec the app actually handed the agent, with a
// non-zero config, so an empty struct (a dropped hop) cannot pass.
func TestCreateThreadsTheImageConfigIntoTheGuestSpec(t *testing.T) {
	ref, err := domain.ParseImageRef("registry.test/team/app:1")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}

	want := domain.ImageConfig{
		User:       "1000",
		WorkingDir: "/app",
		Env:        []string{"MODE=test"},
		Entrypoint: []string{"/bin/entrypoint"},
		Cmd:        []string{"--serve"},
	}
	store := &imageConfigStore{cfg: want}

	h := newHarness()
	h.artifacts = nil // unused from here; the store above is the one under test
	deps := h.deps()
	deps.Artifacts = store
	h.uc = NewCreateSandbox(deps)

	cmd := validCreateCommand()
	cmd.Image = ref.String()
	cmd.ID = "sb-config"
	if _, err := h.uc.CreateSandbox(context.Background(), cmd); err != nil {
		t.Fatalf("CreateSandbox: %v", err)
	}

	specs := h.agent.Specs()
	if len(specs) != 1 {
		t.Fatalf("Provision was called %d times, want exactly 1", len(specs))
	}
	got := specs[0].ImageConfig

	if len(store.images) != 1 || store.images[0] != ref {
		t.Fatalf("Materialize was asked for %v, want [%v]", store.images, ref)
	}
	if got.User != want.User {
		t.Errorf("GuestSpec.ImageConfig.User = %q, want %q from the ingested artifact; a "+
			"dropped hop leaves the container spec with no user, so -gid-policy has no "+
			"uid-only form to decide the gid for", got.User, want.User)
	}
	if got.WorkingDir != want.WorkingDir {
		t.Errorf("GuestSpec.ImageConfig.WorkingDir = %q, want %q", got.WorkingDir, want.WorkingDir)
	}
	if len(got.Env) != len(want.Env) || got.Env[0] != want.Env[0] {
		t.Errorf("GuestSpec.ImageConfig.Env = %v, want %v", got.Env, want.Env)
	}
	if len(got.Entrypoint) != 1 || got.Entrypoint[0] != want.Entrypoint[0] {
		t.Errorf("GuestSpec.ImageConfig.Entrypoint = %v, want %v", got.Entrypoint, want.Entrypoint)
	}
	if len(got.Cmd) != 1 || got.Cmd[0] != want.Cmd[0] {
		t.Errorf("GuestSpec.ImageConfig.Cmd = %v, want %v", got.Cmd, want.Cmd)
	}
}
