package artifacts

import (
	"context"
	"sync"
	"testing"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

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

func (g *gatedSource) pull(ctx context.Context, ref domain.ImageRef) (domain.ImageConfig, []layerBlob, error) {
	g.once.Do(func() { close(g.gate) })
	select {
	case <-g.release:
	case <-ctx.Done():
		return domain.ImageConfig{}, nil, ctx.Err()
	}
	return g.fixtureSource.pull(ctx, ref)
}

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
	var builderArt ports.Artifact
	var builderErr error
	go func() {
		defer close(builderDone)
		builderArt, builderErr = store.Materialize(context.Background(), ref)
	}()

	// Wait until the builder is inside pull, so the waiter is certainly behind
	// it on the waiter branch.
	<-src.gate

	waiterDone := make(chan struct{})
	var waiterArt ports.Artifact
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
