package tests

import (
	"aiboxd/internal/adapters/outbound/network/testkit"
	"aiboxd/internal/domain/sandbox/model"
	"errors"
	"strings"
	"testing"
)

// failingAttachmentRecorder records the host peer normally and fails the uplink
// step after the firewall rules are installed, which is the exact sequence
// Egress runs when recording the attachment fails after applyFirewall.
type failingAttachmentRecorder struct{ err error }

func (r failingAttachmentRecorder) RecordHostPeer(att model.Attachment, vh, hostVethIP string) (model.Attachment, error) {
	return att.WithHostPeer(vh, hostVethIP)
}

func (r failingAttachmentRecorder) RecordUplink(att model.Attachment, _ string) (model.Attachment, error) {
	return att, r.err
}

// TestEgressFailureAfterFirewallForgetsRecordedUplink pins that an unwind
// after recordUplink clears the in-memory uplink record: a later DetachRule on
// an attachment that never got egress must not act on a stale record and run
// firewall deletes for rules this process does not own.
func TestEgressFailureAfterFirewallForgetsRecordedUplink(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	e := egressSliceAdapter(rec, iptablesBackend)
	e.Recorder = failingAttachmentRecorder{err: errors.New("simulated post-firewall failure")}
	att := egressAttachOK(t)

	if _, err := e.Egress(ctx(), att); err == nil {
		t.Fatal("Egress returned nil after the attachment recorder failed")
	}
	installed := rec.Lines()
	if findIndex(installed, "-A POSTROUTING", "-o "+provenUplink) < 0 {
		t.Fatalf("fixture: Egress failed before installing the masquerade rule:\n  %s",
			strings.Join(installed, "\n  "))
	}

	before := len(rec.Lines())
	var errs []error
	e.DetachRule(ctx(), att, &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}
	if after := rec.Lines()[before:]; len(after) != 0 {
		t.Errorf("a failed Egress left the uplink recorded, so DetachRule ran firewall commands for an attachment that never got egress:\n  %s",
			strings.Join(after, "\n  "))
	}
}

// TestEgressSuccessKeepsRecordedUplink pins the other half: on success the undo
// stack never runs, so the uplink record survives for teardown to delete the
// rule that was actually installed.
func TestEgressSuccessKeepsRecordedUplink(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	e := egressSliceAdapter(rec, iptablesBackend)
	att := egressAttachOK(t)
	if _, err := e.Egress(ctx(), att); err != nil {
		t.Fatalf("Egress: %v", err)
	}

	before := len(rec.Lines())
	var errs []error
	e.DetachRule(ctx(), att, &errs)
	if len(errs) != 0 {
		t.Fatalf("DetachRule: %v", errs)
	}
	after := rec.Lines()[before:]
	if findIndex(after, "POSTROUTING", "-o "+provenUplink) < 0 {
		t.Errorf("successful Egress did not keep the uplink record for teardown; DetachRule emitted:\n  %s",
			strings.Join(after, "\n  "))
	}
}
