package tests

import (
	"testing"

	"aiboxd/internal/domain/sandbox"
)

// TestRepoAddOnChangeObservesPutAndMutationsAlongsideThePersistenceHook pins the
// second-observer seam: the persistence hook installed by SetOnChange keeps its
// func() contract, while AddOnChange observers receive the sandbox that changed.
// Both fire on Put and on a successful mutation, outside the repo lock; a refused
// mutation fires neither.
func TestRepoAddOnChangeObservesPutAndMutationsAlongsideThePersistenceHook(t *testing.T) {
	r := sandbox.NewRepo()
	persistCalls := 0
	r.SetOnChange(func() { persistCalls++ })

	var observed []string
	r.AddOnChange(func(sb *sandbox.Sandbox) {
		_ = r.IDs() // would deadlock if observers ran under the repo lock
		observed = append(observed, sb.ID())
	})

	sb := newTestSandbox(t)
	r.Put(sb)
	if persistCalls != 1 {
		t.Fatalf("persistence hook calls after Put = %d, want 1", persistCalls)
	}
	if len(observed) != 1 || observed[0] != sb.ID() {
		t.Fatalf("observers after Put = %v, want [%s]", observed, sb.ID())
	}

	if err := sb.Advance(sandbox.StateBooting); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if persistCalls != 2 {
		t.Fatalf("persistence hook calls after Advance = %d, want 2", persistCalls)
	}
	if len(observed) != 2 {
		t.Fatalf("observers after Advance = %v, want 2 calls", observed)
	}

	// A refused mutation fires nothing.
	if err := sb.NewSession(); err == nil {
		t.Fatal("NewSession in Booting succeeded, want refusal")
	}
	if persistCalls != 2 || len(observed) != 2 {
		t.Fatalf("refused mutation fired hooks: persist=%d observed=%d", persistCalls, len(observed))
	}

	// A sandbox Put after AddOnChange is bound to the observers too.
	sb2 := newTestSandbox(t)
	rec := sb2.Record()
	rec.ID = "sb-2"
	sb2, err := sandbox.NewSandboxFromRecord(rec)
	if err != nil {
		t.Fatalf("NewSandboxFromRecord: %v", err)
	}
	r.Put(sb2)
	if len(observed) != 3 || observed[2] != "sb-2" {
		t.Fatalf("observers after second Put = %v, want trailing sb-2", observed)
	}
}
