package tests

import (
	"aiboxd/internal/adapters/outbound/network/egress"
	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"aiboxd/internal/domain/sandbox/model"
	"context"
	"errors"
	"strings"
	"testing"
	_ "unsafe"
)

// egressStateMirror mirrors the unexported egressState layout so this external
// test can drive applyFirewall and fail directly.
//
// WHY WHITE-BOX: the only failures Egress can reach after applyFirewall are
// WithHostPeer and WithUplink, and neither can fail for the values derive
// produces (vh is always non-empty and the uplink comes from defaultDev, which
// errors rather than returning ""). So the "later failure" branch has no
// public-API trigger; calling applyFirewall then fail is the exact sequence
// Egress runs when one of those steps does fail.
type egressStateMirror struct {
	e       *egress.Egress
	att     model.Attachment
	tool    ports.FirewallTool
	up      string
	ns      string
	vh      string
	vg      string
	subnet  naming.Subnet
	vgIP    string
	routeTo string
	undo    []func() error
}

//go:linkname egressApplyFirewall aiboxd/internal/adapters/outbound/network/egress.(*egressState).applyFirewall
func egressApplyFirewall(s *egressStateMirror, ctx context.Context) error

//go:linkname egressFail aiboxd/internal/adapters/outbound/network/egress.(*egressState).fail
func egressFail(s *egressStateMirror, step string, err error) error

func newEgressStateMirror(t *testing.T, e *egress.Egress, att model.Attachment) *egressStateMirror {
	t.Helper()
	ns := att.NetworkID()
	subnet := wantSubnetFor(t, ns)
	return &egressStateMirror{
		e:       e,
		att:     att,
		tool:    iptablesTool(),
		up:      provenUplink,
		ns:      ns,
		vh:      vethHostName(ns),
		vg:      vethGuestName(ns),
		subnet:  subnet,
		vgIP:    subnet.NetnsVethIP,
		routeTo: wantedGuestNetwork(t, "sb-1"),
	}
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
	att := egressAttachOK(t)
	st := newEgressStateMirror(t, e, att)

	if err := egressApplyFirewall(st, ctx()); err != nil {
		t.Fatalf("applyFirewall: %v", err)
	}
	if len(st.undo) == 0 {
		t.Fatal("fixture: applyFirewall registered no undo")
	}
	if err := egressFail(st, "record the uplink on the attachment", errors.New("simulated post-firewall failure")); err == nil {
		t.Fatal("fail returned nil")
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
