package tests

import (
	"aiboxd/internal/adapters/inbound/cli/backend/adapters"
	"aiboxd/internal/adapters/inbound/cli/options"
	"os"
	"path/filepath"
	"testing"

	"aiboxd/internal/shared/kernel"
)

// TestArtifactsConfigCarriesTheResolvers is the WIRING assertion for the
// container's /etc/resolv.conf.
//
// The defect it prevents is the shape this project has already shipped four
// times: the value is options.ResolveConfig once at startup, is required by a validator, and
// is then dropped before it reaches the thing that needs it. Here the store is
// what writes the file into every artifact's rootfs, so a config that does not
// carry the list produces a container whose resolv.conf is whatever the image
// shipped — for alpine:3.20, nothing at all, and `wget: bad address`.
//
// The list handed in is the SAME one main passes as `dns` to run and hence to
// GuestSpec.DNS. This asserts the second consumer, not a second decision.
func TestArtifactsConfigCarriesTheResolvers(t *testing.T) {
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
	dns := []string{"198.51.100.2", "203.0.113.9"}
	cfg := options.ArtifactsConfig(o, kernel.GIDRoot, dns)

	if want, got := len(dns), len(cfg.Resolvers); got != want {
		t.Fatalf("artifacts.Config.Resolvers has %d entries, want the %d resolvers "+
			"options.ResolveConfig at startup (%v)", got, want, dns)
	}
	for i, want := range dns {
		if cfg.Resolvers[i] != want {
			t.Errorf("Resolvers[%d] = %q, want %q in the operator's order: "+
				"resolv.conf is tried front to back", i, cfg.Resolvers[i], want)
		}
	}

	// And the config must still be CONSTRUCTIBLE with the list bound: the store
	// copies it, and a config the store rejects would make every select of
	// -backend=real fail at startup.
	if _, err := adapters.ArtifactsNew(cfg); err != nil {
		t.Fatalf("artifactsNew(options.ArtifactsConfig(..., %v)): %v", dns, err)
	}
}
