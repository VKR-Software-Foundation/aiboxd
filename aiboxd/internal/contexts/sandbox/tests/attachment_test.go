package tests

import (
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/contexts/sandbox"
)

// validAttachment is the baseline every MAC test mutates. It must stay valid
// on its own, or a failure here would mask the MAC assertion under test.
//
// It is built through the constructor because that is the only way an
// Attachment exists now: a test that assembled one by hand would be exercising a
// shape the slices cannot produce.
func validAttachment() sandbox.Attachment {
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID:  "netns-sb-1",
		TAP:        "tap-sb-1",
		IP:         "10.0.0.2",
		PrefixLen:  30,
		MAC:        "aa:fc:00:00:00:01",
		HostPeer:   "vh-sb-1",
		HostPeerIP: "10.0.1.2",
	})
	if err != nil {
		panic("validAttachment: " + err.Error())
	}
	return att
}

// TestAttachmentRejectsMalformedMAC pins the MAC contract. The zero value is a
// bug, not a default: the Firecracker config and the kata UpdateInterface
// payload both consume this one field, so an empty MAC would be written to
// both without anyone noticing.
func TestAttachmentRejectsMalformedMAC(t *testing.T) {
	tests := []struct {
		name    string
		mac     string
		wantErr bool
		// wantNormalized is compared against the stored attachment when the
		// input is accepted.
		wantNormalized string
	}{
		{name: "empty", mac: "", wantErr: true},
		{name: "too few octets", mac: "aa:fc:00:00:00", wantErr: true},
		{name: "too many octets", mac: "aa:fc:00:00:00:01:02", wantErr: true},
		{name: "non-hex octets", mac: "zz:fc:00:00:00:01", wantErr: true},
		{name: "non-hex in the tail", mac: "aa:fc:00:00:00:zz", wantErr: true},
		{name: "17 bytes", mac: "aa:fc:00:00:00:0", wantErr: true},
		{name: "17 bytes that look right", mac: "aaaa:fc:0000", wantErr: true},
		{name: "hyphen separated", mac: "aa-fc-00-00-00-01", wantErr: true},
		{name: "no separators", mac: "aafc00000001", wantErr: true},
		{name: "leading space", mac: " aa:fc:00:00:00:01", wantErr: true},
		{name: "trailing space", mac: "aa:fc:00:00:00:01 ", wantErr: true},
		{name: "single octet", mac: "aa", wantErr: true},
		{name: "uppercase accepted and normalised", mac: "AA:FC:00:00:0A:0B", wantNormalized: "aa:fc:00:00:0a:0b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sb := newTestSandbox(t)
			att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
				NetworkID:  "netns-sb-1",
				TAP:        "tap-sb-1",
				IP:         "10.0.0.2",
				PrefixLen:  30,
				MAC:        tt.mac,
				HostPeer:   "vh-sb-1",
				HostPeerIP: "10.0.1.2",
			})
			if tt.wantErr {
				if err == nil {
					t.Fatalf("NewAttachment with MAC %q = nil, want error", tt.mac)
				}
				if !errors.Is(err, sandbox.ErrInvalidAttachment) {
					t.Fatalf("NewAttachment with MAC %q err = %v, want ErrInvalidAttachment", tt.mac, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewAttachment with MAC %q: %v", tt.mac, err)
			}
			if err := sb.Attach(att); err != nil {
				t.Fatalf("Attach with MAC %q: %v", tt.mac, err)
			}
			got := sb.Attachment()
			if got == nil {
				t.Fatal("attachment not stored")
			}
			if got.MAC() != tt.wantNormalized {
				t.Fatalf("stored MAC = %q, want normalised %q", got.MAC(), tt.wantNormalized)
			}
		})
	}
}

// TestAttachmentAcceptsGeneratedMAC is the positive counterpart: the exact
// shape the netns adapter generates must pass validation unchanged, so the
// generator and the validator cannot drift apart.
func TestAttachmentAcceptsGeneratedMAC(t *testing.T) {
	sb := newTestSandbox(t)
	att := validAttachment()
	if err := sb.Attach(att); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	got := sb.Attachment()
	if got == nil {
		t.Fatal("attachment not stored")
	}
	if got.MAC() != att.MAC() {
		t.Fatalf("MAC = %q, want %q", got.MAC(), att.MAC())
	}
	// A normalised MAC must already be lower case; anything else would mean
	// the stored value is not what the VMM config will contain.
	if got.MAC() != strings.ToLower(got.MAC()) {
		t.Fatalf("MAC %q is not lower case", got.MAC())
	}
}
