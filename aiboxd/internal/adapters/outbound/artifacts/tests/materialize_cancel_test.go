package tests

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"aiboxd/internal/adapters/outbound/artifacts"
	"aiboxd/internal/adapters/outbound/artifacts/registry"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
)

// blockingPullSource holds a build inside Pull until release, then returns a
// minimal image config. It counts Pull calls so the test can tell a shared
// build from a second build started after the first caller's cancellation
// evicted the entry.
type blockingPullSource struct {
	gate    chan struct{}
	release chan struct{}
	once    sync.Once
	cfg     image.ImageConfig

	mu    sync.Mutex
	pulls int
}

func (s *blockingPullSource) Pull(ctx context.Context, _ image.ImageRef) (image.ImageConfig, []registry.LayerBlob, error) {
	s.mu.Lock()
	s.pulls++
	s.mu.Unlock()
	s.once.Do(func() { close(s.gate) })
	select {
	case <-s.release:
		return s.cfg, nil, nil
	case <-ctx.Done():
		return image.ImageConfig{}, nil, ctx.Err()
	}
}

func (s *blockingPullSource) pullCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pulls
}

// TestMaterializeSharedBuildSurvivesFirstCallerCancellation pins that the
// shared build is detached from the first caller's context: cancelling that
// caller returns its own context error, but the waiting caller still receives
// the built artifact and the entry is not evicted.
func TestMaterializeSharedBuildSurvivesFirstCallerCancellation(t *testing.T) {
	src := &blockingPullSource{
		gate:    make(chan struct{}),
		release: make(chan struct{}),
		// Owned by this process so the build's chown of the working directory
		// does not need root; mkfs is emulated so no ext4 tool is needed.
		cfg: image.ImageConfig{User: fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())},
	}
	store := newTestStoreWithConfig(t, artifacts.Config{
		Source: src,
		Run:    func(_ context.Context, _ string, _ ...string) error { return nil },
		Strip:  func(string) error { return nil },
	})
	ref := mustRef(t, "fixture.test/cancel-first:1")

	firstCtx, cancelFirst := context.WithCancel(context.Background())
	firstDone := make(chan error, 1)
	go func() {
		_, err := store.Materialize(firstCtx, ref)
		firstDone <- err
	}()

	// Wait until the first caller is the builder inside Pull.
	<-src.gate

	secondDone := make(chan struct{})
	var secondArt sandbox.Artifact
	var secondErr error
	go func() {
		defer close(secondDone)
		secondArt, secondErr = store.Materialize(context.Background(), ref)
	}()

	cancelFirst()
	select {
	case err := <-firstDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("first Materialize = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first caller did not return after its context was cancelled")
	}

	close(src.release)
	select {
	case <-secondDone:
		if secondErr != nil {
			t.Fatalf("second Materialize = %v, want the shared build to survive the first caller's cancellation", secondErr)
		}
		if secondArt.ImagePath == "" {
			t.Fatal("second Materialize returned an artifact with no ImagePath")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second waiter did not finish after the build was released")
	}

	if got := src.pullCount(); got != 1 {
		t.Errorf("Pull calls = %d, want 1: the first caller's cancellation evicted the shared build", got)
	}
}
