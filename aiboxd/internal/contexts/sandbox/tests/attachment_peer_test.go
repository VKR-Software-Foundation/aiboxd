package tests

import (
	"errors"
	"testing"

	"aiboxd/internal/contexts/sandbox"
)

// HostPeer and HostPeerIP are the HOST end of the veth pair that carries a
// sandbox's egress. Detach receives only the stored sandbox.Attachment, so an attachment
// that records a host peer but no address (or the reverse) cannot be unwound: the
// veth outlives its namespace and leaks a device plus a NAT rule for the life of
// the host. They are therefore validated as a PAIR.

// TestAttachmentRejectsAHalfRecordedHostPeer: one field without the other is the
// shape a wiring fault produces, and it is not a deletable veth.
func TestAttachmentRejectsAHalfRecordedHostPeer(t *testing.T) {
	tests := []struct {
		name       string
		hostPeer   string
		hostPeerIP string
		wantErr    bool
	}{
		{name: "neither recorded", hostPeer: "", hostPeerIP: ""},
		{name: "both recorded", hostPeer: "vh-sb-1", hostPeerIP: "10.0.1.2"},
		{name: "peer without an address", hostPeer: "vh-sb-1", hostPeerIP: "", wantErr: true},
		{name: "address without a peer", hostPeer: "", hostPeerIP: "10.0.1.2", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sb := newTestSandbox(t)
			att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
				NetworkID:  "netns-sb-1",
				TAP:        "tap-sb-1",
				IP:         "10.0.0.2",
				PrefixLen:  30,
				MAC:        "aa:fc:00:00:00:01",
				HostPeer:   tt.hostPeer,
				HostPeerIP: tt.hostPeerIP,
			})
			if !tt.wantErr {
				if err != nil {
					t.Fatalf("NewAttachment(peer=%q ip=%q) = %v, want nil", tt.hostPeer, tt.hostPeerIP, err)
				}
				if err := sb.Attach(att); err != nil {
					t.Fatalf("Attach(peer=%q ip=%q) = %v, want nil", tt.hostPeer, tt.hostPeerIP, err)
				}
				got := sb.Attachment()
				if got == nil || got.HostPeer() != tt.hostPeer || got.HostPeerIP() != tt.hostPeerIP {
					t.Fatalf("stored attachment = %+v, want the pair (%q, %q)", got, tt.hostPeer, tt.hostPeerIP)
				}
				return
			}
			if !errors.Is(err, sandbox.ErrInvalidAttachment) {
				t.Fatalf("NewAttachment(peer=%q ip=%q) = %v, want ErrInvalidAttachment", tt.hostPeer, tt.hostPeerIP, err)
			}
			if sb.Attachment() != nil {
				t.Fatal("a rejected attachment was stored")
			}
		})
	}
}

// TestAttachRejectsAHalfHostPeerAfterGenerated keeps the pair check in force for
// the value the netns adapter produces: an Egress result that named the veth but
// not its address is refused rather than stored as an undeletable attachment.
//
// The refusal now happens at CONSTRUCTION, so the half pair cannot even exist to
// be handed to Attach. That is the stronger form: Attach can no longer be the
// only guard on a shape every caller could build.
func TestAttachRejectsAHalfHostPeerAfterGenerated(t *testing.T) {
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID:  "netns-sb-1",
		TAP:        "tap-sb-1",
		IP:         "10.0.0.2",
		PrefixLen:  30,
		MAC:        "aa:fc:00:00:00:01",
		HostPeer:   "vh-sb-1",
		HostPeerIP: "",
	})
	if !errors.Is(err, sandbox.ErrInvalidAttachment) {
		t.Fatalf("NewAttachment with only HostPeer = %v, want ErrInvalidAttachment", err)
	}
	if !att.IsZero() {
		t.Fatalf("a refused construction returned %+v, want the zero value", att)
	}
}
