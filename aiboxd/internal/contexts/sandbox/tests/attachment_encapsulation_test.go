package tests

import (
	"errors"
	"testing"

	"aiboxd/internal/contexts/sandbox"
)

// This file pins the ATTACHMENT's encapsulation invariants from OUTSIDE the
// slice: the value object is constructed only through a constructor that
// validates, and its parts are read (never written) by the slices that consume
// it. A struct whose fields are settable by every caller is a value object that
// validates nothing: the pair rule below was enforced at `Attach` while any
// caller could still assemble the half-recorded shape and hand it to a Detach
// that had no way to refuse it.

// TestAttachmentIsConstructedOnlyThroughItsValidator: every field of a valid
// attachment survives a round trip through the constructor, and the accessors
// answer the values the constructor was given. A field that a constructor
// silently drops is a field the VMM config and the agent would not receive.
func TestAttachmentIsConstructedOnlyThroughItsValidator(t *testing.T) {
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID:  "netns-sb-1",
		TAP:        "tap-sb-1",
		IP:         "10.0.0.2",
		PrefixLen:  30,
		MAC:        "Aa:Fc:00:00:0A:0B",
		HostPeer:   "vh-sb-1",
		HostPeerIP: "10.0.1.2",
	})
	if err != nil {
		t.Fatalf("NewAttachment: %v", err)
	}
	if got := att.NetworkID(); got != "netns-sb-1" {
		t.Errorf("NetworkID = %q, want netns-sb-1", got)
	}
	if got := att.TAP(); got != "tap-sb-1" {
		t.Errorf("TAP = %q, want tap-sb-1", got)
	}
	if got := att.IP(); got != "10.0.0.2" {
		t.Errorf("IP = %q, want 10.0.0.2", got)
	}
	if got := att.PrefixLen(); got != 30 {
		t.Errorf("PrefixLen = %d, want 30", got)
	}
	// The constructor stores the canonical lower-case MAC, which is the form the
	// Firecracker config and the kata payload both receive.
	if got := att.MAC(); got != "aa:fc:00:00:0a:0b" {
		t.Errorf("MAC = %q, want the canonical lower-case form", got)
	}
	if got := att.HostPeer(); got != "vh-sb-1" {
		t.Errorf("HostPeer = %q, want vh-sb-1", got)
	}
	if got := att.HostPeerIP(); got != "10.0.1.2" {
		t.Errorf("HostPeerIP = %q, want 10.0.1.2", got)
	}
}

// TestAttachmentConstructorRefusesWhatValidateRefused: the checks that used to
// run only inside Sandbox.Attach now run at construction, so a value object that
// exists is a value object that was validated. The cases are validate's table.
func TestAttachmentConstructorRefusesWhatValidateRefused(t *testing.T) {
	valid := sandbox.AttachmentSpec{
		NetworkID:  "netns-sb-1",
		TAP:        "tap-sb-1",
		IP:         "10.0.0.2",
		PrefixLen:  30,
		MAC:        "aa:fc:00:00:00:01",
		HostPeer:   "vh-sb-1",
		HostPeerIP: "10.0.1.2",
	}
	tests := []struct {
		name   string
		mutate func(*sandbox.AttachmentSpec)
	}{
		{name: "no network id", mutate: func(s *sandbox.AttachmentSpec) { s.NetworkID = "" }},
		{name: "no TAP", mutate: func(s *sandbox.AttachmentSpec) { s.TAP = "" }},
		{name: "no guest IP", mutate: func(s *sandbox.AttachmentSpec) { s.IP = "" }},
		{name: "negative prefix", mutate: func(s *sandbox.AttachmentSpec) { s.PrefixLen = -1 }},
		{name: "prefix over 32", mutate: func(s *sandbox.AttachmentSpec) { s.PrefixLen = 33 }},
		{name: "no MAC", mutate: func(s *sandbox.AttachmentSpec) { s.MAC = "" }},
		{name: "malformed MAC", mutate: func(s *sandbox.AttachmentSpec) { s.MAC = "aa-fc-00-00-00-01" }},
		{name: "peer without an address", mutate: func(s *sandbox.AttachmentSpec) { s.HostPeerIP = "" }},
		{name: "address without a peer", mutate: func(s *sandbox.AttachmentSpec) { s.HostPeer = "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec := valid
			tt.mutate(&spec)
			if got, err := sandbox.NewAttachment(spec); err == nil {
				t.Fatalf("NewAttachment(%+v) = %+v, nil; want ErrInvalidAttachment", spec, got)
			} else if !errors.Is(err, sandbox.ErrInvalidAttachment) {
				t.Fatalf("NewAttachment(%+v) = %v, want ErrInvalidAttachment", spec, err)
			}
		})
	}
	// The control: the unmutated spec must construct, or every case above would
	// pass for the wrong reason.
	if _, err := sandbox.NewAttachment(valid); err != nil {
		t.Fatalf("NewAttachment(valid) = %v, want nil", err)
	}
}

// TestAttachmentWithHostPeerReturnsACopy: Egress records the host end on the
// value it returns. It must not write through a shared copy: an attachment the
// aggregate already holds must be unaffected, or a refused Egress would leave a
// half-recorded pair behind.
func TestAttachmentWithHostPeerReturnsACopy(t *testing.T) {
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID: "netns-sb-1",
		TAP:       "tap-sb-1",
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       "aa:fc:00:00:00:01",
	})
	if err != nil {
		t.Fatalf("NewAttachment: %v", err)
	}
	with, err := att.WithHostPeer("vh-sb-1", "10.0.1.2")
	if err != nil {
		t.Fatalf("WithHostPeer: %v", err)
	}
	if got := with.HostPeer(); got != "vh-sb-1" {
		t.Errorf("returned HostPeer = %q, want vh-sb-1", got)
	}
	if got := with.HostPeerIP(); got != "10.0.1.2" {
		t.Errorf("returned HostPeerIP = %q, want 10.0.1.2", got)
	}
	// The receiver must be UNCHANGED: it is a value, and a method that wrote
	// through it would be observable by the caller that held the original.
	if got := att.HostPeer(); got != "" {
		t.Errorf("receiver HostPeer = %q after WithHostPeer, want it unchanged", got)
	}
	if got := att.HostPeerIP(); got != "" {
		t.Errorf("receiver HostPeerIP = %q after WithHostPeer, want it unchanged", got)
	}
	// A HALF pair is refused here too, because this is the other construction
	// path: it would otherwise be the hole the pair rule left open.
	if _, err := att.WithHostPeer("vh-sb-1", ""); !errors.Is(err, sandbox.ErrInvalidAttachment) {
		t.Errorf("WithHostPeer(peer, no address) = %v, want ErrInvalidAttachment", err)
	}
	if _, err := att.WithHostPeer("", "10.0.1.2"); !errors.Is(err, sandbox.ErrInvalidAttachment) {
		t.Errorf("WithHostPeer(no peer, address) = %v, want ErrInvalidAttachment", err)
	}
}

// TestAttachmentWithoutLiveHandlesDropsTheNamespaceAndTAP: what a stop applies.
// The handles are gone from the host; the address metadata is still true of a
// stopped, resumable sandbox and must survive, which is what `stop -json` renders
// its record from.
func TestAttachmentWithoutLiveHandlesDropsTheNamespaceAndTAP(t *testing.T) {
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
		t.Fatalf("NewAttachment: %v", err)
	}
	kept := att.WithoutLiveHandles()
	if got := kept.NetworkID(); got != "" {
		t.Errorf("NetworkID = %q, want it dropped", got)
	}
	if got := kept.TAP(); got != "" {
		t.Errorf("TAP = %q, want it dropped", got)
	}
	if got := kept.IP(); got != "10.0.0.2" {
		t.Errorf("IP = %q, want the address kept", got)
	}
	if got := kept.PrefixLen(); got != 30 {
		t.Errorf("PrefixLen = %d, want the address kept", got)
	}
	if got := kept.MAC(); got != "aa:fc:00:00:00:01" {
		t.Errorf("MAC = %q, want it kept", got)
	}
	if got := kept.HostPeer(); got != "vh-sb-1" {
		t.Errorf("HostPeer = %q, want it kept", got)
	}
	if got := att.NetworkID(); got != "netns-sb-1" {
		t.Errorf("receiver NetworkID = %q after WithoutLiveHandles, want it unchanged", got)
	}
}

// TestAttachmentWithGuestAddressReturnsACopy: Egress records the guest address
// this sandbox's id derives on the value it returns. As with WithHostPeer it must
// not write through a shared copy, and the prefix it records must be validated —
// a refused wiring step must not leave a half-set address behind.
func TestAttachmentWithGuestAddressReturnsACopy(t *testing.T) {
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID: "netns-sb-1",
		TAP:       "tap-sb-1",
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       "aa:fc:00:00:00:01",
	})
	if err != nil {
		t.Fatalf("NewAttachment: %v", err)
	}
	with, err := att.WithGuestAddress("10.0.0.6", 29)
	if err != nil {
		t.Fatalf("WithGuestAddress: %v", err)
	}
	if got := with.IP(); got != "10.0.0.6" {
		t.Errorf("returned IP = %q, want 10.0.0.6", got)
	}
	if got := with.PrefixLen(); got != 29 {
		t.Errorf("returned PrefixLen = %d, want 29", got)
	}
	// The receiver must be UNCHANGED.
	if got := att.IP(); got != "10.0.0.2" {
		t.Errorf("receiver IP = %q after WithGuestAddress, want it unchanged", got)
	}
	if got := att.PrefixLen(); got != 30 {
		t.Errorf("receiver PrefixLen = %d after WithGuestAddress, want it unchanged", got)
	}
	// The other construction path validates too.
	if _, err := att.WithGuestAddress("", 30); !errors.Is(err, sandbox.ErrInvalidAttachment) {
		t.Errorf("WithGuestAddress(no ip) = %v, want ErrInvalidAttachment", err)
	}
	if _, err := att.WithGuestAddress("10.0.0.6", 33); !errors.Is(err, sandbox.ErrInvalidAttachment) {
		t.Errorf("WithGuestAddress(prefix 33) = %v, want ErrInvalidAttachment", err)
	}
}

// TestZeroAttachmentIsRecognisable: a failed Attach returns the zero value, and
// Detach has always treated it as "nothing was created". The predicate states
// that rule once instead of the adapter spelling two empty fields inline.
func TestZeroAttachmentIsRecognisable(t *testing.T) {
	var zero sandbox.Attachment
	if !zero.IsZero() {
		t.Error("the zero Attachment = not IsZero; a failed Attach would not be recognised")
	}
	att, err := sandbox.NewAttachment(sandbox.AttachmentSpec{
		NetworkID: "netns-sb-1",
		TAP:       "tap-sb-1",
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       "aa:fc:00:00:00:01",
	})
	if err != nil {
		t.Fatalf("NewAttachment: %v", err)
	}
	if att.IsZero() {
		t.Error("a constructed Attachment = IsZero, so Detach would skip a live namespace")
	}
}
