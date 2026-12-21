package tests

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
)

// The fakes feed every app and HTTP test, so their new verbs must be as
// observable and as injectable as the old ones: a resume path that quietly called
// the wrong agent verb, or a sweep the app forgot to call, has to be visible in a
// test that does not import an adapter.

// TestFakeArtifactStoreSnapshotVerbs pins Preserve/Reopen/DiscardWritable/
// SweepTransient: recording order, recording contents, deterministic paths, and
// error injection.
func TestFakeArtifactStoreSnapshotVerbs(t *testing.T) {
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

	// Preserve returns a positive size, because a caller that sizes a snapshot
	// from it must not be handed a zero that looks like an empty disk.
	size, err := s.Preserve(ctx, "sb-1")
	if err != nil {
		t.Fatalf("Preserve: %v", err)
	}
	if size <= 0 {
		t.Errorf("Preserve size = %d, want a positive size", size)
	}

	// Reopen marks the artifact WRITABLE, like the real store: the caller boots
	// from WritablePath, and a zero there is a sandbox with no vdb.
	reopened, err := s.Reopen(ctx, art, "sb-1")
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	if reopened.WritablePath == "" {
		t.Fatal("Reopen returned no WritablePath: the resume boots from it")
	}
	if again, err := s.Reopen(ctx, art, "sb-1"); err != nil || again.WritablePath != reopened.WritablePath {
		t.Fatalf("Reopen(sb-1) twice = %q, %v; want the same path (deterministic like Writable)",
			again.WritablePath, err)
	}
	if other, _ := s.Reopen(ctx, art, "sb-2"); other.WritablePath == reopened.WritablePath {
		t.Fatalf("Reopen(sb-1) and Reopen(sb-2) both returned %q", reopened.WritablePath)
	}

	if err := s.DiscardWritable(ctx, "sb-1"); err != nil {
		t.Fatalf("DiscardWritable: %v", err)
	}
	removed, err := s.SweepTransient(ctx, []string{"sb-1"}, []string{"snap-1"})
	if err != nil {
		t.Fatalf("SweepTransient: %v", err)
	}
	if removed != 0 { // the fake removes nothing; it only records
		t.Fatalf("SweepTransient = %d, want 0: the fake has no tree to sweep", removed)
	}

	want := []string{
		"artifact.Materialize",
		"artifact.Preserve",
		"artifact.Reopen", "artifact.Reopen", "artifact.Reopen",
		"artifact.DiscardWritable",
		"artifact.SweepTransient",
	}
	if got := rec.Calls(); !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if got := s.Preserved(); !reflect.DeepEqual(got, []string{"sb-1"}) {
		t.Errorf("Preserved() = %v, want [sb-1]", got)
	}
	if got := s.Reopened(); !reflect.DeepEqual(got, []string{"sb-1", "sb-1", "sb-2"}) {
		t.Errorf("Reopened() = %v, want [sb-1 sb-1 sb-2]", got)
	}
	if got := s.DiscardedWritables(); !reflect.DeepEqual(got, []string{"sb-1"}) {
		t.Errorf("DiscardedWritables() = %v, want [sb-1]", got)
	}
	if got := s.Sweeps(); len(got) != 1 || !reflect.DeepEqual(got[0].Sandboxes, []string{"sb-1"}) ||
		!reflect.DeepEqual(got[0].Snapshots, []string{"snap-1"}) {
		t.Errorf("Sweeps() = %+v, want one sweep of ([sb-1], [snap-1])", got)
	}

	// Error injection, one verb at a time, each error its own sentinel so a
	// caller's branch can be driven.
	boom := errors.New("boom")
	s.PreserveErr, s.ReopenErr, s.DiscardWritableErr, s.SweepErr = boom, boom, boom, boom
	if _, err := s.Preserve(ctx, "sb-1"); !errors.Is(err, boom) {
		t.Errorf("Preserve err = %v, want boom", err)
	}
	if _, err := s.Reopen(ctx, art, "sb-1"); !errors.Is(err, boom) {
		t.Errorf("Reopen err = %v, want boom", err)
	}
	if err := s.DiscardWritable(ctx, "sb-1"); !errors.Is(err, boom) {
		t.Errorf("DiscardWritable err = %v, want boom", err)
	}
	if _, err := s.SweepTransient(ctx, nil, nil); !errors.Is(err, boom) {
		t.Errorf("SweepTransient err = %v, want boom", err)
	}
}

// TestFakeAgentRecordsSyncAndResume pins the agent's two new verbs.
//
// Resume behaves like Provision on purpose — it records the GuestSpec and does
// NOT wipe any fake filesystem — because the app-level resume test asserts the
// guest sees the same identity a create would have given it; a fake that reset
// its own per-sandbox state would hide a resume that lost the writable.
func TestFakeAgentRecordsSyncAndResume(t *testing.T) {
	rec := fake.NewRecorder()
	a := fake.NewAgent(rec)
	ctx := context.Background()
	m := &fake.Machine{}

	if err := a.Sync(ctx, m); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	spec := sandbox.GuestSpec{SandboxID: "sb-resume", Hostname: "sb-resume"}
	if err := a.Resume(ctx, m, spec); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	if got, want := rec.Calls(), []string{"agent.Sync", "agent.Resume"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	if a.SyncCalls() != 1 || a.ResumeCalls() != 1 {
		t.Fatalf("sync=%d resume=%d, want 1 each", a.SyncCalls(), a.ResumeCalls())
	}
	if got := a.ResumeSpecs(); len(got) != 1 || got[0].SandboxID != "sb-resume" {
		t.Fatalf("ResumeSpecs() = %+v, want the spec Resume was given", got)
	}
	// Provision is NOT what a resume recorded: the two verbs stay separable, or
	// an app test could not tell "the resume re-provisioned" from "a create ran".
	if a.ProvisionCalls() != 0 || len(a.Specs()) != 0 {
		t.Fatal("Resume was recorded as Provision")
	}

	boom := errors.New("boom")
	a.FailSync(boom)
	a.FailResume(boom)
	if err := a.Sync(ctx, m); !errors.Is(err, boom) {
		t.Errorf("Sync err = %v, want boom", err)
	}
	if err := a.Resume(ctx, m, spec); !errors.Is(err, boom) {
		t.Errorf("Resume err = %v, want boom", err)
	}
}
