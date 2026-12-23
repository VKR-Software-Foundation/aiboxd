package tests

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/domain/session"
	"aiboxd/internal/shared/image"
)

func testRecord(id string, createdAt int64) session.Record {
	return session.Record{
		ID:          id,
		SandboxID:   "sb-1",
		ProjectID:   "prj_a",
		Memory:      256,
		VCPUs:       1,
		Region:      "iad1",
		Timeout:     60000,
		Cwd:         "/vercel/sandbox",
		Status:      session.StatusStopped,
		RequestedAt: createdAt,
		CreatedAt:   createdAt,
		UpdatedAt:   createdAt + 1,
	}
}

// TestCatalogueAppendRecordsSortedAndValidates pins that Append validates the
// record, stores one copy per session id, and Records returns them ordered by
// createdAt then id so a list is deterministic across map iteration.
func TestCatalogueAppendRecordsSortedAndValidates(t *testing.T) {
	cat := session.NewCatalogue()

	late := testRecord("sess_sb-1_2", 2000)
	early := testRecord("sess_sb-1", 1000)
	if err := cat.Append(late); err != nil {
		t.Fatalf("Append late: %v", err)
	}
	if err := cat.Append(early); err != nil {
		t.Fatalf("Append early: %v", err)
	}
	// Re-appending the same id replaces rather than duplicates.
	if err := cat.Append(early); err != nil {
		t.Fatalf("Append early again: %v", err)
	}

	got := cat.Records()
	if len(got) != 2 {
		t.Fatalf("Records len = %d, want 2: %+v", len(got), got)
	}
	if got[0].ID != early.ID || got[1].ID != late.ID {
		t.Errorf("Records order = [%s, %s], want [%s, %s]", got[0].ID, got[1].ID, early.ID, late.ID)
	}

	bad := testRecord("sess_sb-1_3", 3000)
	bad.Status = "bogus"
	if err := cat.Append(bad); !errors.Is(err, session.ErrInvalidRecord) {
		t.Errorf("Append invalid status = %v, want ErrInvalidRecord", err)
	}
	empty := testRecord("", 3000)
	if err := cat.Append(empty); !errors.Is(err, session.ErrInvalidRecord) {
		t.Errorf("Append empty id = %v, want ErrInvalidRecord", err)
	}
	if got := cat.Records(); len(got) != 2 {
		t.Errorf("invalid appends changed the catalogue: %+v", got)
	}
}

// TestCatalogueLoadIsAtomic pins that Load validates the whole batch before
// replacing the catalogue, and rejects duplicate ids.
func TestCatalogueLoadIsAtomic(t *testing.T) {
	cat := session.NewCatalogue()
	original := testRecord("sess_sb-1", 1000)
	if err := cat.Append(original); err != nil {
		t.Fatalf("Append: %v", err)
	}

	replacement := testRecord("sess_sb-2", 5000)
	bad := testRecord("sess_sb-2_2", 6000)
	bad.Status = "bogus"
	if err := cat.Load([]session.Record{replacement, bad}); !errors.Is(err, session.ErrInvalidRecord) {
		t.Errorf("Load with invalid record = %v, want ErrInvalidRecord", err)
	}
	if got := cat.Records(); len(got) != 1 || got[0].ID != original.ID {
		t.Errorf("failed Load changed the catalogue: %+v", got)
	}

	dup := testRecord("sess_sb-2", 5000)
	if err := cat.Load([]session.Record{replacement, dup}); !errors.Is(err, session.ErrInvalidRecord) {
		t.Errorf("Load with duplicate id = %v, want ErrInvalidRecord", err)
	}

	if err := cat.Load([]session.Record{replacement}); err != nil {
		t.Fatalf("Load valid: %v", err)
	}
	if got := cat.Records(); len(got) != 1 || got[0].ID != replacement.ID {
		t.Errorf("Load did not replace the catalogue: %+v", got)
	}
}

// TestCatalogueOnChangeFiresOnAppendNotLoad pins the persistence hook contract.
func TestCatalogueOnChangeFiresOnAppendNotLoad(t *testing.T) {
	cat := session.NewCatalogue()
	calls := 0
	cat.SetOnChange(func() { calls++ })

	if err := cat.Append(testRecord("sess_sb-1", 1000)); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if calls != 1 {
		t.Fatalf("Append hook calls = %d, want 1", calls)
	}
	if err := cat.Append(testRecord("", 1000)); err == nil {
		t.Fatal("invalid Append succeeded, want refusal")
	}
	if calls != 1 {
		t.Fatalf("refused Append hook calls = %d, want still 1", calls)
	}
	if err := cat.Load([]session.Record{testRecord("sess_sb-1_2", 2000)}); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if calls != 1 {
		t.Fatalf("Load fired the hook: calls = %d, want still 1 (restore happens before wiring)", calls)
	}
}

func testSandbox(t *testing.T, id string, stopReason string, snapshotAt time.Time) *sandbox.Sandbox {
	t.Helper()
	ref, err := image.ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}
	mem, err := sandbox.NewMemoryMiB(256)
	if err != nil {
		t.Fatalf("NewMemoryMiB: %v", err)
	}
	cpu, err := sandbox.NewVCPUs(1)
	if err != nil {
		t.Fatalf("NewVCPUs: %v", err)
	}
	sb, err := sandbox.NewSandbox(id, ref, mem, cpu)
	if err != nil {
		t.Fatalf("NewSandbox: %v", err)
	}
	if err := sb.Advance(sandbox.StateBooting); err != nil {
		t.Fatalf("Advance Booting: %v", err)
	}
	if err := sb.Advance(sandbox.StateReady); err != nil {
		t.Fatalf("Advance Ready: %v", err)
	}
	if err := sb.Advance(sandbox.StateStopping); err != nil {
		t.Fatalf("Advance Stopping: %v", err)
	}
	snapID := ""
	if stopReason == sandbox.StopReasonSnapshot {
		snapID = "snap-1"
	}
	if err := sb.SettleStop(snapID, snapshotAt, stopReason, true); err != nil {
		t.Fatalf("SettleStop: %v", err)
	}
	return sb
}

func testView(id string) session.ViewData {
	return session.ViewData{
		Region:           "iad1",
		Timeout:          60000,
		Cwd:              "/vercel/sandbox",
		RequestedAt:      1000,
		CreatedAt:        1000,
		UpdatedAt:        2000,
		ProjectID:        "prj_a",
		SourceSnapshotID: "snap-0",
	}
}

// TestCatalogueAttachRecordsEndedSessionOnEpochAdvance pins the append rule: the
// FIRST observation of a sandbox (Put at create) appends nothing; an epoch
// advance appends exactly the session that ended, carrying the stop bookkeeping
// and the view's wire fields; a non-epoch mutation appends nothing.
func TestCatalogueAttachRecordsEndedSessionOnEpochAdvance(t *testing.T) {
	repo := sandbox.NewRepo()
	cat := session.NewCatalogue()
	cat.Attach(repo, testView)

	sb := testSandbox(t, "sb-1", "", time.Time{})
	repo.Put(sb)
	if got := cat.Records(); len(got) != 0 {
		t.Fatalf("Put (first sighting) appended %+v, want none", got)
	}

	if err := sb.NewSession(); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	got := cat.Records()
	if len(got) != 1 {
		t.Fatalf("epoch advance appended %d records, want 1: %+v", len(got), got)
	}
	want := session.Record{
		ID:               "sess_sb-1",
		SandboxID:        "sb-1",
		ProjectID:        "prj_a",
		Memory:           256,
		VCPUs:            1,
		Region:           "iad1",
		Timeout:          60000,
		Cwd:              "/vercel/sandbox",
		Status:           session.StatusStopped,
		RequestedAt:      1000,
		CreatedAt:        1000,
		UpdatedAt:        2000,
		SourceSnapshotID: "snap-0",
	}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("ended session record = %+v, want %+v", got[0], want)
	}

	// Settling the new epoch is not an epoch advance: no second record.
	if err := sb.SettleResume(); err != nil {
		t.Fatalf("SettleResume: %v", err)
	}
	if got := cat.Records(); len(got) != 1 {
		t.Fatalf("non-epoch mutation appended %d records, want still 1: %+v", len(got), got)
	}
}

// TestCatalogueAttachCarriesStopReasonAndSnapshotTimes pins that a session that
// ended because of a snapshot keeps stopReason, stoppedAt and snapshottedAt in
// its history record.
func TestCatalogueAttachCarriesStopReasonAndSnapshotTimes(t *testing.T) {
	repo := sandbox.NewRepo()
	cat := session.NewCatalogue()
	cat.Attach(repo, testView)

	captured := time.UnixMilli(1500).UTC()
	sb := testSandbox(t, "sb-2", sandbox.StopReasonSnapshot, captured)
	repo.Put(sb)
	if err := sb.NewSession(); err != nil {
		t.Fatalf("NewSession: %v", err)
	}

	got := cat.Records()
	if len(got) != 1 {
		t.Fatalf("epoch advance appended %d records, want 1: %+v", len(got), got)
	}
	rec := got[0]
	if rec.ID != "sess_sb-2" {
		t.Errorf("record id = %q, want sess_sb-2", rec.ID)
	}
	if rec.StopReason != sandbox.StopReasonSnapshot {
		t.Errorf("stopReason = %q, want %q", rec.StopReason, sandbox.StopReasonSnapshot)
	}
	if rec.StoppedAt != 2000 {
		t.Errorf("stoppedAt = %d, want the view's stop time 2000", rec.StoppedAt)
	}
	if rec.SnapshottedAt != 1500 {
		t.Errorf("snapshottedAt = %d, want the capture time 1500", rec.SnapshottedAt)
	}
}

// TestCatalogueAttachSeedsRestoredSandboxes pins that Attach seeds the epoch of
// sandboxes already in the repo, so a restored epoch-2 sandbox does not fabricate
// an epoch-1 record on its next mutation when history was already loaded.
func TestCatalogueAttachSeedsRestoredSandboxes(t *testing.T) {
	repo := sandbox.NewRepo()
	rec := sandbox.Record{
		ID:           "sb-restored",
		Image:        mustImageRef(t),
		MemoryMiB:    sandbox.MemoryMiB(256),
		VCPUs:        sandbox.VCPUs(1),
		State:        sandbox.StateStopped,
		SessionEpoch: 2,
	}
	sb, err := sandbox.NewSandboxFromRecord(rec)
	if err != nil {
		t.Fatalf("NewSandboxFromRecord: %v", err)
	}
	repo.Put(sb)

	cat := session.NewCatalogue()
	cat.Attach(repo, testView)
	if got := cat.Records(); len(got) != 0 {
		t.Fatalf("Attach appended %+v, want none", got)
	}
	if err := sb.NewSession(); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	got := cat.Records()
	if len(got) != 1 || got[0].ID != "sess_sb-restored_2" {
		t.Fatalf("after resume of restored sandbox = %+v, want only sess_sb-restored_2", got)
	}
}

// TestCatalogueObservedRecordsAlwaysValidate pins the totality the observer's
// store relies on: every record observe builds from a sandbox satisfies
// ValidateRecord, so the observer has no rejected append to discard.
func TestCatalogueObservedRecordsAlwaysValidate(t *testing.T) {
	repo := sandbox.NewRepo()
	cat := session.NewCatalogue()
	cat.Attach(repo, testView)

	for _, id := range []string{"sb-1", "sb-2"} {
		sb := testSandbox(t, id, sandbox.StopReasonSnapshot, time.UnixMilli(1500).UTC())
		repo.Put(sb)
		if err := sb.NewSession(); err != nil {
			t.Fatalf("%s NewSession: %v", id, err)
		}
	}
	got := cat.Records()
	if len(got) != 2 {
		t.Fatalf("observed records = %d, want 2: %+v", len(got), got)
	}
	for _, rec := range got {
		if err := session.ValidateRecord(rec); err != nil {
			t.Errorf("observed record %q fails validation: %v", rec.ID, err)
		}
	}
}

func mustImageRef(t *testing.T) image.ImageRef {
	t.Helper()
	ref, err := image.ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatalf("ParseImageRef: %v", err)
	}
	return ref
}
