package model

import (
	"fmt"
	"strings"
)

// Attachment is the network side of a sandbox: the netns/namespace identity,
// the TAP the VMM binds, the guest address that TAP serves, and the hardware
// address the guest interface carries.
//
// It is a VALUE OBJECT: every instance is produced by NewAttachment (or one of
// the two derivations below, WithHostPeer and WithoutLiveHandles, which route
// through the same validation), and its parts are read-only. The fields are
// private on purpose — the pair rule and the MAC shape are enforced once, at
// construction, instead of at every call site that could assemble a value.
type Attachment struct {
	networkID string
	tap       string
	ip        string
	prefixLen int
	// mac is the guest interface's hardware address in colon-separated,
	// lower-case, six-octet form (aa:fc:00:00:00:01). It is a required field,
	// not an optional one: the Firecracker config and the kata-agent
	// UpdateInterface payload both consume this single value, so a zero value
	// would be written to both and fail in the guest rather than here.
	mac string
	// hostPeer is the host end of the veth pair that carries the sandbox's
	// egress, and hostPeerIP the address on it. Both are empty for an
	// attachment that never got egress (a create that failed before the
	// network was wired, and every attachment recorded before egress existed).
	//
	// They are recorded ON the attachment because Detach receives only the
	// stored copy: it has no other way to find the veth it must delete, and a
	// veth that outlives its namespace leaks a host device and a NAT rule for
	// the life of the host.
	hostPeer   string
	hostPeerIP string
	// uplink is the host device the sandbox's MASQUERADE rule was installed on,
	// and "" when no egress rule was installed. It is recorded ON the attachment
	// so teardown after a process restart deletes the rule that was actually
	// inserted instead of one matching the host's current default route.
	uplink string
}

// AttachmentSpec is the construction input for an Attachment: the fields a
// network adapter produces from a sandbox id. It exists so the constructor takes
// one argument with named fields rather than seven positionals a caller could
// transpose.
type AttachmentSpec struct {
	NetworkID  string
	TAP        string
	IP         string
	PrefixLen  int
	MAC        string
	HostPeer   string
	HostPeerIP string
	Uplink     string
}

// NewAttachment validates spec and returns the value object it describes. The
// MAC is stored in its canonical lower-case form, which is the form the VMM
// config and the agent both receive.
//
// The zero value is NOT valid (it names no namespace, TAP, address or MAC), and
// an ordinary create never constructs one: Attach returns the zero attachment
// only as the error return of a failed adapter call, which Detach recognises
// with IsZero.
func NewAttachment(spec AttachmentSpec) (Attachment, error) {
	a := Attachment{
		networkID:  spec.NetworkID,
		tap:        spec.TAP,
		ip:         spec.IP,
		prefixLen:  spec.PrefixLen,
		mac:        strings.ToLower(spec.MAC),
		hostPeer:   spec.HostPeer,
		hostPeerIP: spec.HostPeerIP,
		uplink:     spec.Uplink,
	}
	if err := a.validate(); err != nil {
		return Attachment{}, err
	}
	return a, nil
}

// NetworkID is the netns handle the VMM is jailed into.
func (a Attachment) NetworkID() string { return a.networkID }

// TAP is the host tap device the VMM binds.
func (a Attachment) TAP() string { return a.tap }

// IP is the guest's address on the TAP segment.
func (a Attachment) IP() string { return a.ip }

// PrefixLen is the prefix length of IP.
func (a Attachment) PrefixLen() int { return a.prefixLen }

// MAC is the guest interface's hardware address, in canonical lower-case form.
func (a Attachment) MAC() string { return a.mac }

// HostPeer is the host veth end that carries egress, or "" when none was wired.
func (a Attachment) HostPeer() string { return a.hostPeer }

// HostPeerIP is the address on HostPeer, or "" with it.
func (a Attachment) HostPeerIP() string { return a.hostPeerIP }

// Uplink is the host device the sandbox's MASQUERADE rule was installed on, or
// "" when no egress rule was installed (including attachments recorded before
// the uplink was stored).
func (a Attachment) Uplink() string { return a.uplink }

// IsZero reports whether a carries nothing. It is what a failed Attach returns,
// and Detach treats it as "nothing was created".
func (a Attachment) IsZero() bool { return a == Attachment{} }

// WithHostPeer returns a copy of a with the host veth pair recorded. It is what
// Egress applies once the veth and its NAT rule exist, and it validates the pair
// because it is the second construction path: a half-recorded pair names a
// device Detach cannot fully unwind.
func (a Attachment) WithHostPeer(peer, ip string) (Attachment, error) {
	if peer == "" != (ip == "") {
		return Attachment{}, fmt.Errorf("%w: host peer %q and address %q must both be set or both be empty",
			ErrInvalidAttachment, peer, ip)
	}
	a.hostPeer, a.hostPeerIP = peer, ip
	return a, nil
}

// WithUplink returns a copy of a with the host uplink recorded. It is what
// Egress applies once the NAT rule exists, and it requires a host peer because
// an uplink without one names no egress path teardown could unwind.
func (a Attachment) WithUplink(uplink string) (Attachment, error) {
	if uplink == "" {
		return Attachment{}, fmt.Errorf("%w: attachment has no uplink", ErrInvalidAttachment)
	}
	if a.hostPeer == "" {
		return Attachment{}, fmt.Errorf("%w: uplink %q recorded without a host peer",
			ErrInvalidAttachment, uplink)
	}
	a.uplink = uplink
	return a, nil
}

// WithGuestAddress returns a copy of a with the guest address set to ip/prefix.
//
// It is what Egress applies to record the address this sandbox's own id derives,
// and it exists so the adapter never writes the field directly. The argument is
// validated like any other construction path: an empty address or an
// out-of-range prefix is a veth wiring step that cannot be undone.
func (a Attachment) WithGuestAddress(ip string, prefixLen int) (Attachment, error) {
	if ip == "" {
		return Attachment{}, fmt.Errorf("%w: attachment has no guest IP", ErrInvalidAttachment)
	}
	if prefixLen < 0 || prefixLen > 32 {
		return Attachment{}, fmt.Errorf("%w: prefix length %d out of range", ErrInvalidAttachment, prefixLen)
	}
	a.ip, a.prefixLen = ip, prefixLen
	return a, nil
}

// WithoutLiveHandles returns a copy of a with the LIVE handles dropped — the
// namespace and the TAP — keeping the ADDRESS metadata (guest IP, prefix, MAC,
// host peer).
//
// The split is what a stop applies. The handles are what must not survive the
// stop: the netns and the TAP are gone, so serving them would point a reader (or
// a later Detach) at a dead namespace. The address metadata is still true of a
// stopped, resumable sandbox, and a reader renders its record from it, so
// dropping the whole value made a stopped sandbox report no address at all.
func (a Attachment) WithoutLiveHandles() Attachment {
	a.networkID = ""
	a.tap = ""
	return a
}

func (a Attachment) validate() error {
	if a.networkID == "" {
		return fmt.Errorf("%w: attachment has no network id", ErrInvalidAttachment)
	}
	if a.tap == "" {
		return fmt.Errorf("%w: attachment has no TAP device", ErrInvalidAttachment)
	}
	if a.ip == "" {
		return fmt.Errorf("%w: attachment has no guest IP", ErrInvalidAttachment)
	}
	if a.prefixLen < 0 || a.prefixLen > 32 {
		return fmt.Errorf("%w: prefix length %d out of range", ErrInvalidAttachment, a.prefixLen)
	}
	if err := validateMAC(a.mac); err != nil {
		return err
	}
	// The host veth and its address are a PAIR: Detach receives only this stored
	// copy, so a half-recorded pair names a device it cannot fully unwind. Stating
	// it here means a wiring fault fails at Attach, before the sandbox exists,
	// rather than leaking a veth and its NAT rule for the life of the host.
	if a.hostPeer == "" != (a.hostPeerIP == "") {
		return fmt.Errorf("%w: host peer %q and address %q must both be set or both be empty",
			ErrInvalidAttachment, a.hostPeer, a.hostPeerIP)
	}
	if a.uplink != "" && a.hostPeer == "" {
		return fmt.Errorf("%w: uplink %q recorded without a host peer",
			ErrInvalidAttachment, a.uplink)
	}
	return nil
}

// validateMAC checks the six-octet colon form without importing net: the
// domain keeps a stdlib-and-parser-only import set (imports_test.go), and
// net.ParseMAC would also accept hyphen and dot separators that the VMM
// config and the agent both reject.
//
// Accepted: exactly 17 bytes, ':' at indexes 2, 5, 8, 11, 14, and hex
// digits elsewhere. Both cases are accepted here; NewAttachment stores the
// canonical lower-case form, so the value the VMM config and the agent receive
// can only differ from this one in case, never in content.
func validateMAC(mac string) error {
	if mac == "" {
		return fmt.Errorf("%w: attachment has no MAC address", ErrInvalidAttachment)
	}
	if len(mac) != 17 {
		return fmt.Errorf("%w: MAC %q is %d bytes, want 17 as six colon-separated octets", ErrInvalidAttachment, mac, len(mac))
	}
	for i := 0; i < len(mac); i++ {
		c := mac[i]
		if i%3 == 2 {
			if c != ':' {
				return fmt.Errorf("%w: MAC %q has %q at index %d, want ':'", ErrInvalidAttachment, mac, string(c), i)
			}
			continue
		}
		if !isHexDigit(c) {
			return fmt.Errorf("%w: MAC %q has %q at index %d, want a hex digit", ErrInvalidAttachment, mac, string(c), i)
		}
	}
	return nil
}

func isHexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// MachineRef is the host-side identity of a booted microVM.
//
// The number is the pid recorded by the VMM's pid file, which for a jailed
// VMM is written by the jailer as <chroot-root>/<exec-file-basename>.pid — not
// discovered by matching process-table command lines (see README constraint
// 1). It is opaque to the domain beyond being an identity.
type MachineRef int
