package artifacts

import (
	"archive/tar"
	"context"
	"errors"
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

// A layer carrying a device node is refused, in or out of a user namespace, never silently dropped.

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
