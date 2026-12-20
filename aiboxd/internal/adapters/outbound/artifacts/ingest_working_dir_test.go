package artifacts

import (
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
	"context"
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

// The default working directory is opened during ingest and owned by the image's user, idempotently.

// representableUser is the User to give a fixture whose test is NOT about
// ownership: the configured one when this environment can chown to it, and
// root otherwise. A user namespace with one subuid/subgid range maps only 0:0,
// so a fixture that insists on 1000:42 would fail on the environment rather
// than on the pipeline under test. Ownership itself is asserted by
// TestDefaultWorkingDirectoryIsOwnedByTheImageUser, which returns to the
// configured value when the ids are representable.
func representableUser(t *testing.T, cfg image.ImageConfig) image.ImageConfig {
	t.Helper()
	uid, gid, err := cfg.UserIDs(kernel.DefaultUserGroupPolicy)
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
// default (internal/daemon/handlers_sandbox.go:33) and the SDK sends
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
		policy  kernel.UserGroupPolicy
		wantUID uint32
		wantGID uint32
	}{
		{name: "image declares uid:gid", user: "1000:42", policy: kernel.GIDRoot, wantUID: 1000, wantGID: 42},
		{name: "image declares uid only, default policy", user: "1000", policy: kernel.GIDRoot, wantUID: 1000, wantGID: 0},
		{name: "image declares uid only, from-uid policy", user: "1000", policy: kernel.GIDFromUID, wantUID: 1000, wantGID: 1000},
		{name: "image declares no user", user: "", policy: kernel.GIDRoot, wantUID: 0, wantGID: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireApplyCapable(t)
			cfg := fixtureImageConfig()
			cfg.User = tc.user

			// The resolution the pipeline uses, asserted regardless of which ids
			// this sandbox can represent. This is image.ImageConfig.UserIDs —
			// the very call containerSpec makes (payload_spec.go), so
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
