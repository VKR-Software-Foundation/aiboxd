package tests

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/shared/image"
)

// TestFakeArtifactStoreClonePreserved pins the fork disk verb on the double:
// it records the source/destination pair, returns a deterministic per-fork
// writable path (the caller boots from it), and injects an error on demand.
func TestFakeArtifactStoreClonePreserved(t *testing.T) {
	rec := fake.NewRecorder()
	s := fake.NewArtifactStore(rec)
	ctx := context.Background()
	ref, err := image.ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatal(err)
	}
	art, err := s.Materialize(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.ClonePreserved(ctx, art, "sb-src", "sb-fork")
	if err != nil {
		t.Fatalf("ClonePreserved: %v", err)
	}
	want := filepath.Join("/fake/artifacts/writables", "sb-fork", "artifact.ext4")
	if got.WritablePath != want {
		t.Fatalf("ClonePreserved WritablePath = %q, want %q", got.WritablePath, want)
	}
	// Deterministic, like the rest of the fake: same pair, same path.
	again, err := s.ClonePreserved(ctx, art, "sb-src", "sb-fork")
	if err != nil || again.WritablePath != got.WritablePath {
		t.Fatalf("ClonePreserved twice = %q, %v; want the same path", again.WritablePath, err)
	}
	// A different fork gets a different writable.
	other, err := s.ClonePreserved(ctx, art, "sb-src", "sb-fork-2")
	if err != nil || other.WritablePath == got.WritablePath {
		t.Fatalf("second fork path = %q, %v; want a distinct path", other.WritablePath, err)
	}

	wantCalls := []fake.ClonePreservedCall{
		{Source: "sb-src", Dest: "sb-fork"},
		{Source: "sb-src", Dest: "sb-fork"},
		{Source: "sb-src", Dest: "sb-fork-2"},
	}
	if calls := s.ClonedPreserved(); !reflect.DeepEqual(calls, wantCalls) {
		t.Errorf("ClonedPreserved() = %+v, want %+v", calls, wantCalls)
	}
	for _, c := range rec.Calls() {
		if c == "artifact.ClonePreserved" {
			goto recorded
		}
	}
	t.Errorf("calls = %v, want artifact.ClonePreserved recorded", rec.Calls())
recorded:

	boom := errors.New("boom")
	s.ClonePreservedErr = boom
	if _, err := s.ClonePreserved(ctx, art, "sb-src", "sb-fork-3"); !errors.Is(err, boom) {
		t.Errorf("ClonePreserved err = %v, want boom", err)
	}
}
