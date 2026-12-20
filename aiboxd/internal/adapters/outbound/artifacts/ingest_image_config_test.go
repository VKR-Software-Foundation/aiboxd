package artifacts

import (
	"context"
	"sync"
	"testing"

	"aiboxd/internal/adapters/outbound/artifacts/registry"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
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

// The artifact carries the image's User/Env/WorkingDir/Entrypoint/Cmd without aliasing the cache.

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

// TestWaiterCannotMutateTheCachedMaterializeResult is the waiter-branch aliasing
// defect.
//
// entry documents that the ImageConfig slices are copied so a caller cannot
// mutate the cached entry. The builder path copied them; the waiter path
// returned e.artifact as-is, so a caller that waited on a build in flight held
// the cache's own slices and rewrote the config every later sandbox receives.
//
// The mutation is made on the WAITER's result and then observed through a THIRD
// Materialize (a plain cache hit), which is what any later sandbox gets.
func TestWaiterCannotMutateTheCachedMaterializeResult(t *testing.T) {
	requireApplyCapable(t)
	want := representableUser(t, fixtureImageConfig())
	if len(want.Env) == 0 {
		t.Fatal("fixture ImageConfig has no Env; the test cannot observe aliasing")
	}

	src := &gatedSource{
		fixtureSource: newFixtureSource(t, fixtureLayers(), want),
		gate:          make(chan struct{}),
		release:       make(chan struct{}),
	}
	store := newTestStore(t, src.fixtureSource)
	// Point the store at the gating wrapper; the real runner and root stay.
	store.source = src

	ref := mustRef(t, "fixture.test/gated:1")

	builderDone := make(chan struct{})
	var builderArt sandbox.Artifact
	var builderErr error
	go func() {
		defer close(builderDone)
		builderArt, builderErr = store.Materialize(context.Background(), ref)
	}()

	// Wait until the builder is inside pull, so the waiter is certainly behind
	// it on the waiter branch.
	<-src.gate

	waiterDone := make(chan struct{})
	var waiterArt sandbox.Artifact
	var waiterErr error
	go func() {
		defer close(waiterDone)
		waiterArt, waiterErr = store.Materialize(context.Background(), ref)
	}()

	close(src.release)
	<-builderDone
	<-waiterDone
	if builderErr != nil {
		t.Fatalf("builder Materialize: %v", builderErr)
	}
	if waiterErr != nil {
		t.Fatalf("waiter Materialize: %v", waiterErr)
	}

	// A caller that rewrites its own config is exactly what the entry doc
	// promises cannot reach the cache.
	waiterArt.ImageConfig.Env[0] = "MUTATED=1"
	if builderArt.ImageConfig.Env[0] == "MUTATED=1" {
		t.Fatal("the waiter's config is the same slice the builder received: " +
			"the waiter branch returned the cached value without copying it")
	}

	again, err := store.Materialize(context.Background(), ref)
	if err != nil {
		t.Fatalf("third Materialize: %v", err)
	}
	if again.ImageConfig.Env[0] == "MUTATED=1" {
		t.Fatalf("mutating the waiter's config changed what a later Materialize returns "+
			"(Env[0] = %q): the cached entry is corrupt for every later sandbox",
			again.ImageConfig.Env[0])
	}
}

// ==== from materialize_waiter_test.go ====
// gatedSource wraps the fixture so a test can hold one Materialize inside the
// build and run a second caller through the waiter branch (the entry exists and
// its done channel is still open).
//
// The waiter branch is otherwise a timing race: two goroutines usually produce
// one build and one cache hit on the already-built path, which is not the path
// this test exists to cover.
type gatedSource struct {
	*fixtureSource
	gate    chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *gatedSource) pull(ctx context.Context, ref image.ImageRef) (image.ImageConfig, []registry.LayerBlob, error) {
	g.once.Do(func() { close(g.gate) })
	select {
	case <-g.release:
	case <-ctx.Done():
		return image.ImageConfig{}, nil, ctx.Err()
	}
	return g.fixtureSource.pull(ctx, ref)
}
