package tests

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"
)

// TestSandboxRecordRoundTripPreservesEveryField pins that Record() captures
// every persistent field and NewSandboxFromRecord restores the exact aggregate
// without replaying transitions.
func TestSandboxRecordRoundTripPreservesEveryField(t *testing.T) {
	at := mustTime(t)
	sb := newTestSandbox(t)
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID:  "netns-sb-1",
		TAP:        "tap-sb-1",
		IP:         "10.0.0.2",
		PrefixLen:  30,
		MAC:        "AA:FC:00:00:00:01",
		HostPeer:   "vh-sb-1",
		HostPeerIP: "10.0.1.2",
		Uplink:     "eth0",
	})
	if err != nil {
		t.Fatalf("NewAttachment: %v", err)
	}
	if err := sb.Attach(att); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	moveTo(t, sb, sandbox.StateReady)
	if err := sb.SetMachineRef(4242); err != nil {
		t.Fatalf("SetMachineRef: %v", err)
	}
	if err := sb.Advance(sandbox.StateStopping); err != nil {
		t.Fatalf("Advance Stopping: %v", err)
	}
	if err := sb.SettleStop("snap-1", at, sandbox.StopReasonSnapshot, true); err != nil {
		t.Fatalf("SettleStop: %v", err)
	}
	if err := sb.NewSession(); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if err := sb.SettleResume(); err != nil {
		t.Fatalf("SettleResume: %v", err)
	}
	if err := sb.SetMachineRef(4242); err != nil {
		t.Fatalf("SetMachineRef after resume: %v", err)
	}
	if err := sb.Advance(sandbox.StateStopping); err != nil {
		t.Fatalf("Advance Stopping after resume: %v", err)
	}
	if err := sb.SettleStop("snap-2", at, sandbox.StopReasonSnapshot, true); err != nil {
		t.Fatalf("SettleStop after resume: %v", err)
	}

	rec := sb.Record()
	if rec.ID != "sb-1" || rec.Image.String() != "alpine:3.20" || rec.MemoryMiB != 256 || rec.VCPUs != 1 {
		t.Fatalf("record identity/resources = %+v", rec)
	}
	if rec.State != sandbox.StateStopped {
		t.Fatalf("record state = %v, want Stopped", rec.State)
	}
	if rec.MachineRef != 4242 {
		t.Fatalf("record machine ref = %d, want 4242", rec.MachineRef)
	}
	if rec.SessionEpoch != 2 {
		t.Fatalf("record session epoch = %d, want 2", rec.SessionEpoch)
	}
	if rec.CurrentSnapshotID != "snap-2" || !rec.WritablePreserved || !rec.SnapshottedAt.Equal(at) || rec.StopReason != sandbox.StopReasonSnapshot {
		t.Fatalf("record snapshot fields = %+v", rec)
	}
	if rec.Attachment == nil {
		t.Fatal("record attachment = nil")
	}
	wantSpec := sandbox.AttachmentSpec{
		NetworkID:  "netns-sb-1",
		TAP:        "tap-sb-1",
		IP:         "10.0.0.2",
		PrefixLen:  30,
		MAC:        "aa:fc:00:00:00:01",
		HostPeer:   "vh-sb-1",
		HostPeerIP: "10.0.1.2",
		Uplink:     "eth0",
	}
	if *rec.Attachment != wantSpec {
		t.Fatalf("record attachment = %+v, want %+v", *rec.Attachment, wantSpec)
	}

	restored, err := sandbox.NewSandboxFromRecord(rec)
	if err != nil {
		t.Fatalf("NewSandboxFromRecord: %v", err)
	}
	if got := restored.Record(); !reflect.DeepEqual(got, rec) {
		t.Fatalf("restored record = %+v, want %+v", got, rec)
	}
	if got := restored.Attachment(); got == nil || got.MAC() != "aa:fc:00:00:00:01" {
		t.Fatalf("restored attachment = %+v, want canonical MAC", got)
	}
	if restored.CurrentSessionID() != sandbox.SessionID("sb-1", 2) {
		t.Fatalf("restored session id = %q, want epoch 2 id", restored.CurrentSessionID())
	}
}

// TestSandboxRecordCopyIsIndependent pins that Record returns a copy: mutating
// the returned spec must not change the aggregate.
func TestSandboxRecordCopyIsIndependent(t *testing.T) {
	sb := newTestSandbox(t)
	if err := sb.Attach(validAttachment()); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	rec := sb.Record()
	rec.Attachment.IP = "10.9.9.9"
	if got := sb.Attachment().IP(); got == "10.9.9.9" {
		t.Fatal("mutating the record's attachment changed the aggregate")
	}
}

// TestNewSandboxFromRecordRejectsInvalidFields pins validation on restore.
func TestNewSandboxFromRecordRejectsInvalidFields(t *testing.T) {
	img := mustImage(t, "alpine:3.20")
	valid := sandbox.Record{
		ID:           "sb-1",
		Image:        img,
		MemoryMiB:    sandbox.MemoryMiB(256),
		VCPUs:        sandbox.VCPUs(1),
		State:        sandbox.StateStopped,
		SessionEpoch: 1,
	}
	badAtt := sandbox.AttachmentSpec{
		NetworkID: "netns-sb-1", TAP: "tap-sb-1", IP: "10.0.0.2", PrefixLen: 30, MAC: "not-a-mac",
	}
	tests := []struct {
		name string
		mut  func(*sandbox.Record)
	}{
		{name: "empty id", mut: func(r *sandbox.Record) { r.ID = "" }},
		{name: "path id", mut: func(r *sandbox.Record) { r.ID = "../sb" }},
		{name: "unset image", mut: func(r *sandbox.Record) { r.Image = image.ImageRef{} }},
		{name: "invalid memory", mut: func(r *sandbox.Record) { r.MemoryMiB = sandbox.MemoryMiB(1) }},
		{name: "invalid vcpus", mut: func(r *sandbox.Record) { r.VCPUs = sandbox.VCPUs(0) }},
		{name: "unknown state", mut: func(r *sandbox.Record) { r.State = sandbox.State(99) }},
		{name: "negative state", mut: func(r *sandbox.Record) { r.State = sandbox.State(-1) }},
		{name: "invalid epoch", mut: func(r *sandbox.Record) { r.SessionEpoch = 0 }},
		{name: "invalid snapshot id", mut: func(r *sandbox.Record) { r.CurrentSnapshotID = "../snap" }},
		{name: "invalid attachment", mut: func(r *sandbox.Record) { r.Attachment = &badAtt }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := valid
			tt.mut(&rec)
			sb, err := sandbox.NewSandboxFromRecord(rec)
			if err == nil {
				t.Fatalf("NewSandboxFromRecord(%+v) = %+v, nil; want an error", rec, sb)
			}
			if sb != nil {
				t.Fatalf("NewSandboxFromRecord returned a sandbox on error: %+v", sb)
			}
		})
	}
}

// TestNewSandboxFromRecordRejectsInvalidStateSentinel pins the state error is
// typed, not a bare string.
func TestNewSandboxFromRecordRejectsInvalidStateSentinel(t *testing.T) {
	_, err := sandbox.NewSandboxFromRecord(sandbox.Record{
		ID:           "sb-1",
		Image:        mustImage(t, "alpine:3.20"),
		MemoryMiB:    sandbox.MemoryMiB(256),
		VCPUs:        sandbox.VCPUs(1),
		State:        sandbox.State(99),
		SessionEpoch: 1,
	})
	if !errors.Is(err, sandbox.ErrInvalidState) {
		t.Fatalf("err = %v, want ErrInvalidState", err)
	}
}

// TestReconcileAfterRestartMapsEveryStateAndClearsLiveHandles pins the restart
// reconciliation table: non-terminal states become Failed, Stopped/Failed stay,
// machine ref and live network handles are cleared, address metadata is kept,
// and a second call changes nothing.
func TestReconcileAfterRestartMapsEveryStateAndClearsLiveHandles(t *testing.T) {
	wantState := map[sandbox.State]sandbox.State{
		sandbox.StatePending:      sandbox.StateFailed,
		sandbox.StateBooting:      sandbox.StateFailed,
		sandbox.StateReady:        sandbox.StateFailed,
		sandbox.StateStopping:     sandbox.StateFailed,
		sandbox.StateSnapshotting: sandbox.StateFailed,
		sandbox.StateStopped:      sandbox.StateStopped,
		sandbox.StateFailed:       sandbox.StateFailed,
	}
	att := &sandbox.AttachmentSpec{
		NetworkID:  "netns-sb-1",
		TAP:        "tap-sb-1",
		IP:         "10.0.0.2",
		PrefixLen:  30,
		MAC:        "aa:fc:00:00:00:01",
		HostPeer:   "vh-sb-1",
		HostPeerIP: "10.0.1.2",
	}
	for _, from := range allStates() {
		t.Run(from.String(), func(t *testing.T) {
			rec := sandbox.Record{
				ID:                "sb-1",
				Image:             mustImage(t, "alpine:3.20"),
				MemoryMiB:         sandbox.MemoryMiB(256),
				VCPUs:             sandbox.VCPUs(1),
				State:             from,
				Attachment:        att,
				MachineRef:        4242,
				SessionEpoch:      2,
				CurrentSnapshotID: "snap-1",
				WritablePreserved: true,
				SnapshottedAt:     mustTime(t),
				StopReason:        sandbox.StopReasonSnapshot,
			}
			sb, err := sandbox.NewSandboxFromRecord(rec)
			if err != nil {
				t.Fatalf("NewSandboxFromRecord: %v", err)
			}
			if err := sb.ReconcileAfterRestart(); err != nil {
				t.Fatalf("ReconcileAfterRestart: %v", err)
			}
			if got := sb.State(); got != wantState[from] {
				t.Fatalf("state = %v, want %v", got, wantState[from])
			}
			if got := sb.MachineRef(); got != 0 {
				t.Fatalf("machine ref = %d, want 0 after restart", got)
			}
			got := sb.Attachment()
			if got == nil {
				t.Fatal("attachment = nil, want address metadata kept")
			}
			if got.NetworkID() != "" || got.TAP() != "" {
				t.Fatalf("live handles survived restart: network=%q tap=%q", got.NetworkID(), got.TAP())
			}
			if got.IP() != "10.0.0.2" || got.PrefixLen() != 30 || got.MAC() != "aa:fc:00:00:00:01" ||
				got.HostPeer() != "vh-sb-1" || got.HostPeerIP() != "10.0.1.2" {
				t.Fatalf("address metadata was dropped: %+v", got)
			}
			if got := sb.CurrentSnapshotID(); got != "snap-1" {
				t.Fatalf("snapshot reference = %q, want kept", got)
			}
			if !sb.WritablePreserved() {
				t.Fatal("writablePreserved was cleared")
			}
			if got := sb.CurrentSessionEpoch(); got != 2 {
				t.Fatalf("epoch = %d, want 2 kept", got)
			}

			first := sb.Record()
			if err := sb.ReconcileAfterRestart(); err != nil {
				t.Fatalf("second ReconcileAfterRestart: %v", err)
			}
			if second := sb.Record(); !reflect.DeepEqual(second, first) {
				t.Fatalf("second reconcile changed the record: %+v -> %+v", first, second)
			}
		})
	}
}

// TestReconcileAfterRestartWithoutAttachment pins a nil attachment stays nil.
func TestReconcileAfterRestartWithoutAttachment(t *testing.T) {
	sb := newTestSandbox(t)
	if err := sb.ReconcileAfterRestart(); err != nil {
		t.Fatalf("ReconcileAfterRestart: %v", err)
	}
	if sb.Attachment() != nil {
		t.Fatalf("attachment = %+v, want nil", sb.Attachment())
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}
}

// TestParseStateRoundTripsEveryState pins the adapter's string encoding hook.
func TestParseStateRoundTripsEveryState(t *testing.T) {
	for _, s := range allStates() {
		got, err := sandbox.ParseState(s.String())
		if err != nil {
			t.Errorf("ParseState(%q): %v", s.String(), err)
			continue
		}
		if got != s {
			t.Errorf("ParseState(%q) = %v, want %v", s.String(), got, s)
		}
	}
	if _, err := sandbox.ParseState("unknown"); !errors.Is(err, sandbox.ErrInvalidState) {
		t.Errorf("ParseState(unknown) = %v, want ErrInvalidState", err)
	}
	if _, err := sandbox.ParseState(""); !errors.Is(err, sandbox.ErrInvalidState) {
		t.Errorf("ParseState(empty) = %v, want ErrInvalidState", err)
	}
}

var _ = time.Time{}
