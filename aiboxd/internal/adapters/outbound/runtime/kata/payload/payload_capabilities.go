package payload

import (
	"fmt"
	"strings"

	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
)

// CapabilityPolicy is the explicit capability grant model for container specs
// and exec processes.
//
// The essential baseline (EssentialCapabilities) is always granted. This type
// chooses the optional capabilities to add and any extra capabilities a caller
// deliberately requests. A nil *CapabilityPolicy is the compatibility default:
// the essential baseline plus every OptionalCapabilities entry (the Moby
// DefaultCapabilities set the runtime has always sent). A non-nil zero
// CapabilityPolicy is the restrictive grant: the essential baseline only.
//
// Images cannot influence this policy: an OCI image config carries no
// capability field, and a label asking for one must change nothing.
type CapabilityPolicy struct {
	// Optional names capabilities from OptionalCapabilities to grant in
	// addition to the essential baseline. An empty slice grants none of them.
	// A name outside OptionalCapabilities is an error, not a silent omission.
	Optional []string

	// Extra names capabilities beyond the essential/optional classification.
	// It is the explicit expansion path for a caller that needs a capability
	// outside the documented sets; each name must start with "CAP_".
	Extra []string
}

// EssentialCapabilities returns a fresh copy of the baseline capability set
// granted to every container and exec process.
//
// These are the capabilities an unprivileged workload contract relies on:
// ownership and permission changes (CAP_CHOWN, CAP_DAC_OVERRIDE, CAP_FOWNER,
// CAP_FSETID), uid/gid switching (CAP_SETUID, CAP_SETGID), binding privileged
// ports (CAP_NET_BIND_SERVICE), chroot(2) inside the container (CAP_SYS_CHROOT),
// and signalling its own processes (CAP_KILL).
func EssentialCapabilities() []string {
	return []string{
		"CAP_CHOWN",
		"CAP_DAC_OVERRIDE",
		"CAP_FSETID",
		"CAP_FOWNER",
		"CAP_SETGID",
		"CAP_SETUID",
		"CAP_NET_BIND_SERVICE",
		"CAP_SYS_CHROOT",
		"CAP_KILL",
	}
}

// OptionalCapabilities returns a fresh copy of the non-essential capabilities
// a caller may opt into through CapabilityPolicy.Optional.
//
//   - CAP_MKNOD: create device nodes and FIFOs.
//   - CAP_NET_RAW: open raw sockets (ping, tcpdump).
//   - CAP_SETFCAP: set file capabilities (security.capability xattrs).
//   - CAP_SETPCAP: manipulate capability sets.
//   - CAP_AUDIT_WRITE: write to the kernel audit log.
func OptionalCapabilities() []string {
	return []string{
		"CAP_MKNOD",
		"CAP_NET_RAW",
		"CAP_SETFCAP",
		"CAP_SETPCAP",
		"CAP_AUDIT_WRITE",
	}
}

// defaultCapabilities returns the compatibility default: the Moby default set
// (essential baseline plus every optional opt-in) applied identically to all
// five OCI capability sets. Kata only applies what the spec names, so an
// omitted set is an absent set.
func defaultCapabilities() *agentgrpc.LinuxCapabilities {
	caps := EssentialCapabilities()
	caps = append(caps, OptionalCapabilities()...)
	return linuxCapabilities(caps)
}

// capabilitiesFor resolves an explicit policy into all five OCI sets. A nil
// policy is the compatibility default; a non-nil policy always includes the
// essential baseline and only the optional/extra names it requests.
func capabilitiesFor(policy *CapabilityPolicy) (*agentgrpc.LinuxCapabilities, error) {
	if policy == nil {
		return defaultCapabilities(), nil
	}
	caps := EssentialCapabilities()
	for _, name := range policy.Optional {
		if !isOptionalCapability(name) {
			return nil, fmt.Errorf("capability policy: unknown optional capability %q "+
				"(allowed optional capabilities: %s)", name, strings.Join(OptionalCapabilities(), ", "))
		}
		caps = appendUnique(caps, name)
	}
	for _, name := range policy.Extra {
		if name == "" || !strings.HasPrefix(name, "CAP_") {
			return nil, fmt.Errorf("capability policy: invalid extra capability %q: "+
				"expected a CAP_* name", name)
		}
		caps = appendUnique(caps, name)
	}
	return linuxCapabilities(caps), nil
}

func isOptionalCapability(name string) bool {
	for _, candidate := range OptionalCapabilities() {
		if candidate == name {
			return true
		}
	}
	return false
}

func appendUnique(caps []string, name string) []string {
	for _, existing := range caps {
		if existing == name {
			return caps
		}
	}
	return append(caps, name)
}

func linuxCapabilities(caps []string) *agentgrpc.LinuxCapabilities {
	return &agentgrpc.LinuxCapabilities{
		Bounding:    append([]string(nil), caps...),
		Effective:   append([]string(nil), caps...),
		Inheritable: append([]string(nil), caps...),
		Permitted:   append([]string(nil), caps...),
		Ambient:     append([]string(nil), caps...),
	}
}
