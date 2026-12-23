package tests

import (
	"context"
	"errors"
	"testing"

	"aiboxd/internal/domain/sandbox"
)

// Fork boots a new sandbox from the source's environment without touching the
// source. These tests state the disk rule (preserved disk cloned vs base image
// written), the independence of the two aggregates, and the compensation that
// leaves neither destination record nor destination disk behind.

func forkCommand(sourceID, destID string) sandbox.ForkCommand {
	return sandbox.ForkCommand{
		SourceID: sourceID,
		DestID:   destID,
		DNS:      []string{"203.0.113.9"},
	}
}

func hasID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

// TestForkCreatesNewSandboxFromSource: a stopped source with a preserved disk
// forks through ClonePreserved, boots a fresh VM provisioned with Resume, and
// lands Ready under the requested name while the source stays Stopped and
// preserved.
func TestForkCreatesNewSandboxFromSource(t *testing.T) {
	h := newSupport()
	src, repo := h.stoppedSandbox(t)
	provisionsBefore := h.agent.ProvisionCalls()
	bootsBefore := len(h.runtime.Specs())
	h.rec.Reset()

	forked, err := h.forker(repo).ForkSandbox(context.Background(), forkCommand(src.ID(), "fork-1"))
	if err != nil {
		t.Fatalf("ForkSandbox: %v", err)
	}
	if forked == nil {
		t.Fatal("ForkSandbox returned a nil sandbox")
	}
	if forked == src {
		t.Fatal("ForkSandbox returned the source aggregate; a fork must be a new sandbox")
	}
	if got := forked.ID(); got != "fork-1" {
		t.Fatalf("forked id = %q, want fork-1", got)
	}
	if got := forked.State(); got != sandbox.StateReady {
		t.Fatalf("forked state = %v, want Ready", got)
	}
	if forked.Image() != src.Image() {
		t.Fatalf("forked image = %v, want the source image %v", forked.Image(), src.Image())
	}
	if forked.MemoryMiB() != src.MemoryMiB() || forked.VCPUs() != src.VCPUs() {
		t.Fatalf("forked resources = (%v, %v), want the source's (%v, %v)",
			forked.MemoryMiB(), forked.VCPUs(), src.MemoryMiB(), src.VCPUs())
	}

	cloned := h.artifacts.ClonedPreserved()
	if len(cloned) != 1 {
		t.Fatalf("ClonePreserved calls = %v, want exactly one", cloned)
	}
	if cloned[0].Source != src.ID() || cloned[0].Dest != "fork-1" {
		t.Fatalf("ClonePreserved = %+v, want source %q dest fork-1", cloned[0], src.ID())
	}
	if hasID(h.artifacts.Writables(), "fork-1") {
		t.Fatalf("Writable(%v): a preserved-disk fork must clone the preserved disk, not the image", h.artifacts.Writables())
	}
	if hasID(h.artifacts.Reopened(), "fork-1") {
		t.Fatalf("Reopen(%v): a fork must not reopen the source's own writable", h.artifacts.Reopened())
	}

	specs := h.runtime.Specs()
	if len(specs) != bootsBefore+1 {
		t.Fatalf("boots = %d, want %d (exactly one new boot)", len(specs), bootsBefore+1)
	}
	last := specs[len(specs)-1]
	if last.SandboxID != "fork-1" || last.WritablePath == "" {
		t.Fatalf("boot spec = %+v, want fork-1 with a writable path", last)
	}
	if got := h.agent.ResumeCalls(); got != 1 {
		t.Fatalf("agent.Resume called %d times, want 1", got)
	}
	if got := h.agent.ProvisionCalls(); got != provisionsBefore {
		t.Fatalf("agent.Provision called %d times, want unchanged %d: a fork re-provisions with Resume", got, provisionsBefore)
	}

	stored, err := repo.Get("fork-1")
	if err != nil {
		t.Fatalf("repo.Get(fork-1): %v", err)
	}
	if stored != forked {
		t.Fatal("the repo does not hold the returned fork aggregate")
	}
	if repo.Live() != 2 {
		t.Fatalf("repo.Live() = %d, want 2 (source + fork)", repo.Live())
	}
	if src.State() != sandbox.StateStopped || !src.WritablePreserved() {
		t.Fatalf("source = (%v, preserved=%v), want Stopped and preserved", src.State(), src.WritablePreserved())
	}
}

// TestForkIsIndependentOfSource: the fork has its own id, session and disk
// lineage, and deleting the source does not remove or stop the fork.
func TestForkIsIndependentOfSource(t *testing.T) {
	h := newSupport()
	src, repo := h.stoppedSandbox(t)

	forked, err := h.forker(repo).ForkSandbox(context.Background(), forkCommand(src.ID(), "fork-1"))
	if err != nil {
		t.Fatalf("ForkSandbox: %v", err)
	}
	if forked.ID() == src.ID() {
		t.Fatal("fork shares the source id")
	}
	if forked.CurrentSessionID() == src.CurrentSessionID() {
		t.Fatalf("fork session id = %q, same as source %q", forked.CurrentSessionID(), src.CurrentSessionID())
	}
	if hasID(h.artifacts.Purged(), src.ID()) ||
		hasID(h.artifacts.Discarded(), src.ID()) ||
		hasID(h.artifacts.DiscardedWritables(), src.ID()) {
		t.Fatalf("fork touched the source's disk: purged=%v discarded=%v discardedWritables=%v",
			h.artifacts.Purged(), h.artifacts.Discarded(), h.artifacts.DiscardedWritables())
	}
	if src.State() != sandbox.StateStopped || !src.WritablePreserved() {
		t.Fatalf("source = (%v, preserved=%v) after fork, want Stopped and preserved", src.State(), src.WritablePreserved())
	}

	if _, err := sandbox.NewDeleteSandbox(h.deps(), repo).DeleteSandbox(context.Background(), src.ID()); err != nil {
		t.Fatalf("delete source: %v", err)
	}
	if _, err := repo.Get(src.ID()); !errors.Is(err, sandbox.ErrSandboxNotFound) {
		t.Fatalf("source still in repo after delete: err = %v", err)
	}
	got, err := repo.Get("fork-1")
	if err != nil {
		t.Fatalf("fork disappeared with the source: %v", err)
	}
	if got != forked || got.State() != sandbox.StateReady {
		t.Fatalf("fork after source delete = (%v, %v), want the same Ready aggregate", got, got.State())
	}
	if hasID(h.artifacts.Purged(), "fork-1") {
		t.Fatalf("deleting the source purged the fork: %v", h.artifacts.Purged())
	}
}

// TestForkCompensatesOnBootFailure: a failure after the destination disk exists
// purges that disk and leaves no destination record, while the source stays
// intact.
func TestForkCompensatesOnBootFailure(t *testing.T) {
	h := newSupport()
	src, repo := h.stoppedSandbox(t)
	boom := errors.New("boot exploded")
	h.runtime.FailBoot(boom)
	h.rec.Reset()

	_, err := h.forker(repo).ForkSandbox(context.Background(), forkCommand(src.ID(), "fork-1"))
	if err == nil {
		t.Fatal("ForkSandbox = nil, want the boot failure")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v does not carry the cause %v", err, boom)
	}
	if !errors.Is(err, sandbox.ErrCompensated) {
		t.Fatalf("err = %v does not wrap ErrCompensated", err)
	}

	if !hasID(h.artifacts.Purged(), "fork-1") {
		t.Fatalf("Purge(%v): the failed fork's destination disk was not purged", h.artifacts.Purged())
	}
	if hasID(h.artifacts.Purged(), src.ID()) {
		t.Fatalf("Purge(%v): the failed fork purged the SOURCE disk", h.artifacts.Purged())
	}
	if _, gerr := repo.Get("fork-1"); !errors.Is(gerr, sandbox.ErrSandboxNotFound) {
		t.Fatalf("repo.Get(fork-1) = %v, want ErrSandboxNotFound: a failed fork leaves no record", gerr)
	}
	if ids := repo.IDs(); len(ids) != 1 || ids[0] != src.ID() {
		t.Fatalf("repo holds %v, want only the source %q", ids, src.ID())
	}
	stored, serr := repo.Get(src.ID())
	if serr != nil || stored != src {
		t.Fatalf("source record = (%v, %v), want the original aggregate intact", stored, serr)
	}
	if src.State() != sandbox.StateStopped || !src.WritablePreserved() {
		t.Fatalf("source = (%v, preserved=%v), want Stopped and preserved", src.State(), src.WritablePreserved())
	}
}

// TestForkCompensationLeavesSourceIntact: a failure AFTER the booted VM is
// provisioned still cleans the destination and leaves the source's record,
// state, preserved flag and disk exactly as they were — and resumable.
func TestForkCompensationLeavesSourceIntact(t *testing.T) {
	h := newSupport()
	src, repo := h.stoppedSandbox(t)
	snapshotBefore := src.CurrentSnapshotID()
	epochBefore := src.CurrentSessionEpoch()
	preservedBefore := src.WritablePreserved()
	boom := errors.New("provision exploded")
	h.agent.FailResume(boom)
	h.rec.Reset()

	_, err := h.forker(repo).ForkSandbox(context.Background(), forkCommand(src.ID(), "fork-1"))
	if err == nil {
		t.Fatal("ForkSandbox = nil, want the provisioning failure")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v does not carry the cause %v", err, boom)
	}

	if !hasID(h.artifacts.Purged(), "fork-1") {
		t.Fatalf("Purge(%v): the failed fork's disk was not purged", h.artifacts.Purged())
	}
	if _, gerr := repo.Get("fork-1"); !errors.Is(gerr, sandbox.ErrSandboxNotFound) {
		t.Fatalf("failed fork left a record: repo.Get(fork-1) = %v", gerr)
	}
	stored, serr := repo.Get(src.ID())
	if serr != nil || stored != src {
		t.Fatalf("source record = (%v, %v), want the original aggregate", stored, serr)
	}
	if src.State() != sandbox.StateStopped {
		t.Fatalf("source state = %v, want Stopped", src.State())
	}
	if src.WritablePreserved() != preservedBefore {
		t.Fatalf("source WritablePreserved = %v, want %v", src.WritablePreserved(), preservedBefore)
	}
	if src.CurrentSnapshotID() != snapshotBefore {
		t.Fatalf("source CurrentSnapshotID = %q, want %q", src.CurrentSnapshotID(), snapshotBefore)
	}
	if src.CurrentSessionEpoch() != epochBefore {
		t.Fatalf("source epoch = %d, want %d", src.CurrentSessionEpoch(), epochBefore)
	}
	if hasID(h.artifacts.Purged(), src.ID()) ||
		hasID(h.artifacts.Discarded(), src.ID()) ||
		hasID(h.artifacts.DiscardedWritables(), src.ID()) {
		t.Fatalf("failed fork touched the source's disk: purged=%v discarded=%v discardedWritables=%v",
			h.artifacts.Purged(), h.artifacts.Discarded(), h.artifacts.DiscardedWritables())
	}

	// The source is still resumable: the failed fork consumed nothing of it.
	h.agent.FailResume(nil)
	res, rerr := sandbox.NewResumeSandbox(h.deps(), repo).ResumeSandbox(
		context.Background(), sandbox.ResumeCommand{ID: src.ID(), DNS: []string{"203.0.113.9"}})
	if rerr != nil || !res.Resumed {
		t.Fatalf("resume source after failed fork: Resumed=%v err=%v", res.Resumed, rerr)
	}
}

// TestForkRefusesDuplicateDestinationName: a destination name already held is
// rejected by the repository before any disk work, so the second fork never
// clones over or purges the first fork's disk.
func TestForkRefusesDuplicateDestinationName(t *testing.T) {
	h := newSupport()
	src, repo := h.stoppedSandbox(t)

	first, err := h.forker(repo).ForkSandbox(context.Background(), forkCommand(src.ID(), "fork-1"))
	if err != nil {
		t.Fatalf("first fork: %v", err)
	}
	clonesBefore := len(h.artifacts.ClonedPreserved())
	purgedBefore := len(h.artifacts.Purged())
	h.rec.Reset()

	_, err = h.forker(repo).ForkSandbox(context.Background(), forkCommand(src.ID(), "fork-1"))
	if !errors.Is(err, sandbox.ErrSandboxExists) {
		t.Fatalf("duplicate fork = %v, want sandbox.ErrSandboxExists", err)
	}
	if got := len(h.artifacts.ClonedPreserved()); got != clonesBefore {
		t.Fatalf("duplicate fork cloned a disk: %v", h.artifacts.ClonedPreserved())
	}
	if got := len(h.artifacts.Purged()); got != purgedBefore {
		t.Fatalf("duplicate fork purged a disk: %v", h.artifacts.Purged())
	}
	if got := h.calls(); len(got) != 0 {
		t.Fatalf("a duplicate fork produced side effects: %v", got)
	}
	got, gerr := repo.Get("fork-1")
	if gerr != nil || got != first || got.State() != sandbox.StateReady {
		t.Fatalf("first fork after duplicate attempt = (%v, %v, state %v), want the original Ready aggregate",
			got, gerr, got.State())
	}
	if src.State() != sandbox.StateStopped || !src.WritablePreserved() {
		t.Fatalf("source = (%v, preserved=%v), want Stopped and preserved", src.State(), src.WritablePreserved())
	}

	// A destination that names the source itself is a duplicate too.
	h.rec.Reset()
	_, err = h.forker(repo).ForkSandbox(context.Background(), forkCommand(src.ID(), src.ID()))
	if !errors.Is(err, sandbox.ErrSandboxExists) {
		t.Fatalf("fork onto source name = %v, want sandbox.ErrSandboxExists", err)
	}
	if got := h.calls(); len(got) != 0 {
		t.Fatalf("a fork onto an existing name produced side effects: %v", got)
	}
	if src.State() != sandbox.StateStopped || !src.WritablePreserved() {
		t.Fatalf("source = (%v, preserved=%v) after refused fork, want Stopped and preserved", src.State(), src.WritablePreserved())
	}
}

// TestForkFromReadySourceUsesBaseImage: a READY source has no preserved disk on
// disk, so the fork is minted from its base image with Writable — not Reopen
// (which would need a preserved disk) and not a refusal.
func TestForkFromReadySourceUsesBaseImage(t *testing.T) {
	h := newSupport()
	src := h.readySandbox(t)
	repo := repoWith(src)
	srcRef := src.MachineRef()
	h.rec.Reset()

	forked, err := h.forker(repo).ForkSandbox(context.Background(), forkCommand(src.ID(), "fork-ready"))
	if err != nil {
		t.Fatalf("ForkSandbox from a Ready source: %v", err)
	}
	if forked.State() != sandbox.StateReady {
		t.Fatalf("forked state = %v, want Ready", forked.State())
	}
	if !hasID(h.artifacts.Writables(), "fork-ready") {
		t.Fatalf("Writable(%v): a source with no preserved disk must fork from its base image", h.artifacts.Writables())
	}
	if got := len(h.artifacts.ClonedPreserved()); got != 0 {
		t.Fatalf("ClonePreserved called %d times from a Ready source, want 0", got)
	}
	if got := len(h.artifacts.Reopened()); got != 0 {
		t.Fatalf("Reopen called %d times, want 0", got)
	}
	if src.State() != sandbox.StateReady {
		t.Fatalf("source state = %v, want Ready", src.State())
	}
	if src.MachineRef() != srcRef {
		t.Fatalf("source machine ref = %v, want unchanged %v", src.MachineRef(), srcRef)
	}
}

// TestForkStoppedWithoutPreservedDiskIsError: a Stopped source with no preserved
// disk on disk is a genuine inconsistency — refused with an error, never
// silently booted from its base image.
func TestForkStoppedWithoutPreservedDiskIsError(t *testing.T) {
	h := newSupport()
	src := sandboxIn(t, sandbox.StateStopped)
	if src.WritablePreserved() {
		t.Fatal("setup: stopped sandbox unexpectedly reports a preserved disk")
	}
	repo := repoWith(src)
	h.rec.Reset()

	_, err := h.forker(repo).ForkSandbox(context.Background(), forkCommand(src.ID(), "fork-1"))
	if err == nil {
		t.Fatal("ForkSandbox from a Stopped source without a preserved disk = nil, want an error")
	}
	if got := h.calls(); len(got) != 0 {
		t.Fatalf("a refused fork produced side effects: %v", got)
	}
	if ids := repo.IDs(); len(ids) != 1 || ids[0] != src.ID() {
		t.Fatalf("repo holds %v, want only the source %q", ids, src.ID())
	}
	if src.State() != sandbox.StateStopped || src.WritablePreserved() {
		t.Fatalf("source = (%v, preserved=%v), want unchanged Stopped and unpreserved", src.State(), src.WritablePreserved())
	}
}

// TestForkOverridesResourcesAndImage: a fork command may override image and
// resources; the source's own values stay untouched.
func TestForkOverridesResourcesAndImage(t *testing.T) {
	h := newSupport()
	src, repo := h.stoppedSandbox(t)
	srcMem, srcCPUs, srcImage := src.MemoryMiB(), src.VCPUs(), src.Image()

	cmd := forkCommand(src.ID(), "fork-big")
	cmd.Image = "debian:12"
	cmd.MemoryMiB = 512
	cmd.VCPUs = 2

	forked, err := h.forker(repo).ForkSandbox(context.Background(), cmd)
	if err != nil {
		t.Fatalf("ForkSandbox with overrides: %v", err)
	}
	if got := forked.Image().String(); got != "debian:12" {
		t.Fatalf("forked image = %q, want debian:12", got)
	}
	if forked.MemoryMiB() != 512 || forked.VCPUs() != 2 {
		t.Fatalf("forked resources = (%v, %v), want (512, 2)", forked.MemoryMiB(), forked.VCPUs())
	}
	if src.MemoryMiB() != srcMem || src.VCPUs() != srcCPUs || src.Image() != srcImage {
		t.Fatalf("source resources/image changed: (%v, %v, %v), want (%v, %v, %v)",
			src.MemoryMiB(), src.VCPUs(), src.Image(), srcMem, srcCPUs, srcImage)
	}
}

// TestForkCompensationKeepsRecordWhenPurgeFails mirrors delete's ordering rule:
// the reserved record is removed only AFTER Purge succeeds, so a failed purge
// leaves a Failed aggregate that names the disk for a later cleanup.
func TestForkCompensationKeepsRecordWhenPurgeFails(t *testing.T) {
	h := newSupport()
	src, repo := h.stoppedSandbox(t)
	boom := errors.New("boot exploded")
	purgeErr := errors.New("disk busy")
	h.runtime.FailBoot(boom)
	h.artifacts.PurgeErr = purgeErr
	h.rec.Reset()

	_, err := h.forker(repo).ForkSandbox(context.Background(), forkCommand(src.ID(), "fork-1"))
	if err == nil {
		t.Fatal("ForkSandbox = nil, want the failure")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v does not carry the cause %v", err, boom)
	}
	if !errors.Is(err, purgeErr) {
		t.Fatalf("err = %v does not carry the purge failure %v", err, purgeErr)
	}
	stored, gerr := repo.Get("fork-1")
	if gerr != nil {
		t.Fatalf("repo.Get(fork-1) = %v, want the Failed record kept for cleanup after a failed purge", gerr)
	}
	if stored.State() != sandbox.StateFailed {
		t.Fatalf("kept record state = %v, want Failed", stored.State())
	}
	if src.State() != sandbox.StateStopped || !src.WritablePreserved() {
		t.Fatalf("source = (%v, preserved=%v), want Stopped and preserved", src.State(), src.WritablePreserved())
	}
}
