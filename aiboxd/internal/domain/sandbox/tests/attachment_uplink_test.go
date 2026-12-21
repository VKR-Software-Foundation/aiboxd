package tests

import (
	"errors"
	"testing"

	"aiboxd/internal/domain/sandbox"
)

// Uplink is the host device a sandbox's MASQUERADE rule was installed on. It is
// recorded on the attachment so teardown after a restart deletes the rule that
// was actually inserted rather than one matching the host's current default
// route. It is optional: attachments created before egress existed, and ones
// that never got egress, carry no uplink.

func TestAttachmentRecordsUplinkWithHostPeer(t *testing.T) {
	sb := newTestSandbox(t)
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID:  "netns-sb-1",
		TAP:        "tap-sb-1",
		IP:         "10.0.0.2",
		PrefixLen:  30,
		MAC:        "aa:fc:00:00:00:01",
		HostPeer:   "vh-sb-1",
		HostPeerIP: "10.0.1.2",
		Uplink:     "eth0",
	})
	if err != nil {
		t.Fatalf("NewAttachment: %v", err)
	}
	if got := att.Uplink(); got != "eth0" {
		t.Errorf("Uplink = %q, want eth0", got)
	}
	if err := sb.Attach(att); err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if got := sb.Attachment().Uplink(); got != "eth0" {
		t.Errorf("stored Uplink = %q, want eth0", got)
	}
}

func TestAttachmentUplinkIsOptionalWithoutHostPeer(t *testing.T) {
	withoutEgress, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID: "netns-sb-1",
		TAP:       "tap-sb-1",
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       "aa:fc:00:00:00:01",
	})
	if err != nil {
		t.Fatalf("NewAttachment without egress: %v", err)
	}
	if got := withoutEgress.Uplink(); got != "" {
		t.Errorf("Uplink without egress = %q, want empty", got)
	}
	legacy, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID:  "netns-sb-1",
		TAP:        "tap-sb-1",
		IP:         "10.0.0.2",
		PrefixLen:  30,
		MAC:        "aa:fc:00:00:00:01",
		HostPeer:   "vh-sb-1",
		HostPeerIP: "10.0.1.2",
	})
	if err != nil {
		t.Fatalf("NewAttachment legacy (host peer, no uplink): %v", err)
	}
	if got := legacy.Uplink(); got != "" {
		t.Errorf("legacy Uplink = %q, want empty", got)
	}
}

func TestAttachmentRejectsUplinkWithoutHostPeer(t *testing.T) {
	_, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID: "netns-sb-1",
		TAP:       "tap-sb-1",
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       "aa:fc:00:00:00:01",
		Uplink:    "eth0",
	})
	if !errors.Is(err, sandbox.ErrInvalidAttachment) {
		t.Fatalf("NewAttachment(uplink without host peer) = %v, want ErrInvalidAttachment", err)
	}
}

func TestAttachmentWithUplinkReturnsACopyAndValidates(t *testing.T) {
	base, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID: "netns-sb-1",
		TAP:       "tap-sb-1",
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       "aa:fc:00:00:00:01",
	})
	if err != nil {
		t.Fatalf("NewAttachment: %v", err)
	}
	withPeer, err := base.WithHostPeer("vh-sb-1", "10.0.1.2")
	if err != nil {
		t.Fatalf("WithHostPeer: %v", err)
	}
	withUplink, err := withPeer.WithUplink("eth0")
	if err != nil {
		t.Fatalf("WithUplink: %v", err)
	}
	if got := withUplink.Uplink(); got != "eth0" {
		t.Errorf("returned Uplink = %q, want eth0", got)
	}
	if got := withPeer.Uplink(); got != "" {
		t.Errorf("receiver Uplink = %q after WithUplink, want it unchanged", got)
	}
	kept := withUplink.WithoutLiveHandles()
	if got := kept.Uplink(); got != "eth0" {
		t.Errorf("Uplink after WithoutLiveHandles = %q, want eth0 kept", got)
	}
	if _, err := base.WithUplink("eth0"); !errors.Is(err, sandbox.ErrInvalidAttachment) {
		t.Errorf("WithUplink without a host peer = %v, want ErrInvalidAttachment", err)
	}
	if _, err := withPeer.WithUplink(""); !errors.Is(err, sandbox.ErrInvalidAttachment) {
		t.Errorf("WithUplink(empty) = %v, want ErrInvalidAttachment", err)
	}
}
