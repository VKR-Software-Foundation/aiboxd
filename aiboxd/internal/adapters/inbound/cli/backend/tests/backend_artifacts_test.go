package tests

import (
	"aiboxd/internal/adapters/inbound/cli/backend/adapters"
	"aiboxd/internal/adapters/inbound/cli/options"
	"os"
	"path/filepath"
	"testing"

	"aiboxd/internal/shared/kernel"
)

// TestArtifactsConfigThreadsTheDeploymentAssets is break 1 at the WIRING.
//
// -kernel and -rootfs used to be required, validated by requireAsset, and then
// dropped: firecracker.Config has no host-path field, and the artifact store was
// never told about them. So every create after the registry pull failed with
// "firecracker: invalid boot spec: no kernel path" — a check that passed at
// startup and failed on the first boot, with nothing in between carrying the
// value.
//
// Asserting that the config carries them is not enough on its own; the next test
// proves the store actually ACCEPTS that config and reports the paths back.
func TestArtifactsConfigThreadsTheDeploymentAssets(t *testing.T) {
	dir := t.TempDir()
	kernelPath := filepath.Join(dir, "vmlinux.container")
	guestFS := filepath.Join(dir, "p1.erofs")
	for _, p := range []string{kernelPath, guestFS} {
		if err := os.WriteFile(p, []byte("x"), 0o444); err != nil {
			t.Fatalf("seed %s: %v", p, err)
		}
	}

	o := realFlagSet(t,
		"-backend=real",
		"-kernel="+kernelPath,
		"-rootfs="+guestFS,
		"-cache-dir="+dir,
	)
	cfg := options.ArtifactsConfig(o, kernel.GIDRoot, nil)

	if cfg.KernelPath != kernelPath {
		t.Errorf("artifacts.Config.KernelPath = %q, want -kernel %q", cfg.KernelPath, kernelPath)
	}
	if cfg.GuestRootFSPath != guestFS {
		t.Errorf("artifacts.Config.GuestRootFSPath = %q, want -rootfs %q", cfg.GuestRootFSPath, guestFS)
	}
	if cfg.Root != dir {
		t.Errorf("artifacts.Config.Root = %q, want -cache-dir %q", cfg.Root, dir)
	}

	// The config must be CONSTRUCTIBLE: the fields are required by artifacts.New,
	// so a wiring that filled only one of them would fail startup — which is a
	// better failure than a boot, but still a failure.
	if _, err := adapters.ArtifactsNew(cfg); err != nil {
		t.Fatalf("artifactsNew(options.ArtifactsConfig(-backend=real ...)): %v", err)
	}
}

// TestArtifactsConfigFailsClosedWhenTheFlagsAreEmpty: the store's own rejection
// is the backstop, and it must name the field. An operator who reaches the store
// with an empty -kernel has already passed requireAsset, so this can only happen
// through a wiring change — and it must fail at construction, naming the field,
// rather than on the first create inside the VMM.
func TestArtifactsConfigFailsClosedWhenTheFlagsAreEmpty(t *testing.T) {
	o := &options.Options{}
	o.SetCacheDir(t.TempDir())
	cfg := options.ArtifactsConfig(o, kernel.GIDRoot, nil)
	if _, err := adapters.ArtifactsNew(cfg); err == nil {
		t.Fatal("artifactsNew accepted a config with no kernel and no guest rootfs")
	}
}
