package tests

import (
	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/sandbox"
	"context"
	"errors"
	"testing"
)

// The fake's stop records the path a real stop would publish the guest's writes
// onto, so an app-level test can assert the data-loss contract without a VM.
//
// It records PATHS and writes no files: the fake's artifact paths are virtual
// (/fake/artifacts/...), and a fake that created a disk with invented content
// would let a test assert state no real run produced.

// TestFakeStopRecordsThePublishedWritable pins that a stop reports the sandbox's
// own writable path — the destination the real adapter copies the jail copy back
// to — rather than a ref, an empty string or a re-derivation.
func TestFakeStopRecordsThePublishedWritable(t *testing.T) {
	rec := fake.NewRecorder()
	rt := fake.NewRuntime(rec)
	ctx := context.Background()
	want := "/fake/artifacts/writables/sb-1/artifact.ext4"

	m, err := rt.Boot(ctx, sandbox.BootSpec{SandboxID: "sb-1", WritablePath: want})
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	if err := rt.Stop(ctx, m); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	got := rt.Published()
	if len(got) != 1 || got[0] != want {
		t.Fatalf("Published() = %v, want exactly [%s]", got, want)
	}
	// Published returns a copy: mutating it must not alter the recording.
	got[0] = "clobbered"
	if rt.Published()[0] != want {
		t.Fatal("Published returned an aliased slice")
	}
}

// TestFakeStopRecordsNoPublicationWhenStopFails: a stop that failed did not
// publish anything, so a test must not read a disk out of it.
func TestFakeStopRecordsNoPublicationWhenStopFails(t *testing.T) {
	rt := fake.NewRuntime(fake.NewRecorder())
	ctx := context.Background()
	m, err := rt.Boot(ctx, sandbox.BootSpec{SandboxID: "sb-1", WritablePath: "/fake/x/artifact.ext4"})
	if err != nil {
		t.Fatalf("Boot: %v", err)
	}
	rt.FailStop(errors.New("injected stop failure"))
	if err := rt.Stop(ctx, m); err == nil {
		t.Fatal("Stop = nil, want the injected failure")
	}
	if got := rt.Published(); len(got) != 0 {
		t.Fatalf("Published() = %v after a failed stop, want none", got)
	}
}
