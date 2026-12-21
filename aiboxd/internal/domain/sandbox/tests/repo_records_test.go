package tests

import (
	"reflect"
	"testing"

	"aiboxd/internal/domain/sandbox"
)

// TestRepoRecordsAreSortedSnapshots pins Records returns one record per stored
// sandbox, sorted by id, independent of the repo map.
func TestRepoRecordsAreSortedSnapshots(t *testing.T) {
	r := sandbox.NewRepo()
	ids := []string{"sb-c", "sb-a", "sb-b"}
	for _, id := range ids {
		rec := sandbox.Record{
			ID:           id,
			Image:        mustImage(t, "alpine:3.20"),
			MemoryMiB:    sandbox.MemoryMiB(256),
			VCPUs:        sandbox.VCPUs(1),
			State:        sandbox.StatePending,
			SessionEpoch: 1,
		}
		sb, err := sandbox.NewSandboxFromRecord(rec)
		if err != nil {
			t.Fatalf("NewSandboxFromRecord(%s): %v", id, err)
		}
		r.Put(sb)
	}
	recs := r.Records()
	var got []string
	for _, rec := range recs {
		got = append(got, rec.ID)
	}
	if want := []string{"sb-a", "sb-b", "sb-c"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Records ids = %v, want %v", got, want)
	}
}

// TestRepoHookAttachesAndFiresOnPutAndAggregateMutation pins that Repo.Put wires
// the repo's hook into each stored sandbox and that both Put and a later
// aggregate mutation call it outside both locks (the hook reads Records and
// IDs).
func TestRepoHookAttachesAndFiresOnPutAndAggregateMutation(t *testing.T) {
	r := sandbox.NewRepo()
	calls := 0
	r.SetOnChange(func() {
		calls++
		_ = r.IDs()
		_ = r.Records()
	})

	sb := newTestSandbox(t)
	r.Put(sb)
	if calls != 1 {
		t.Fatalf("Put hook calls = %d, want 1", calls)
	}
	if err := sb.Advance(sandbox.StateBooting); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	if calls != 2 {
		t.Fatalf("mutation hook calls = %d, want 2", calls)
	}
	// A refused mutation fires nothing.
	if err := sb.NewSession(); err == nil {
		t.Fatal("NewSession in Booting succeeded, want refusal")
	}
	if calls != 2 {
		t.Fatalf("refused mutation hook calls = %d, want still 2", calls)
	}

	// A sandbox Put after the hook was set gets the hook too.
	sb2 := newTestSandbox(t)
	if err := sb2.Attach(validAttachment()); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	// Rename sb2 so both fit in the repo: use a record-built sandbox with id sb-2.
	rec := sb2.Record()
	rec.ID = "sb-2"
	sb2, err := sandbox.NewSandboxFromRecord(rec)
	if err != nil {
		t.Fatalf("NewSandboxFromRecord: %v", err)
	}
	before := calls
	r.Put(sb2)
	if calls != before+1 {
		t.Fatalf("second Put hook calls = %d, want %d", calls, before+1)
	}
	if err := sb2.Advance(sandbox.StateBooting); err != nil {
		t.Fatalf("Advance sb2: %v", err)
	}
	if calls != before+2 {
		t.Fatalf("sb2 mutation hook calls = %d, want %d", calls, before+2)
	}
}
