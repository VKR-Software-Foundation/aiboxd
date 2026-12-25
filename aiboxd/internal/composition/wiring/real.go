package wiring

import (
	"crypto/rand"
	"fmt"

	"aiboxd/internal/adapters/outbound/artifacts"
	"aiboxd/internal/adapters/outbound/network"
	"aiboxd/internal/adapters/outbound/runtime/firecracker"
	"aiboxd/internal/adapters/outbound/runtime/kata"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// This file is the REAL adapter construction: the one sequence that builds the
// host-backed ports.
//
// IT EXISTS SO THERE IS ONE SEQUENCE. The daemon and the resume spike both need
// the artifact store, the Firecracker runtime, the network adapter and the
// packaged guest agent, built from the same values and wired to the same
// uid/gid. Two copies of that sequence is two places for one adapter to gain a
// field the other misses, and the failure is silent: a TAP owned by a uid the
// VMM does not run as boots a guest with no NIC, which reads as a kernel bug.
//
// The values are explicit rather than a flag struct because the two callers
// carry different flag shapes; what they agree on is these fields.

// RealConfig is every value the host adapters need, read once by the caller from
// whatever flags it has.
type RealConfig struct {
	// Artifacts names the cache tree and the two kernel-side paths the store
	// materialises images from.
	ArtifactsRoot   string
	KernelPath      string
	GuestRootFSPath string
	// UserGroupPolicy is the policy the artifact store resolves the default
	// working directory's owner under; it MUST be the same policy the container
	// spec resolves its process gid from, or a non-root container is handed a
	// directory it cannot write.
	UserGroupPolicy kernel.UserGroupPolicy
	// Resolvers is the guest's DNS list. It is never derived here: a caller that
	// derives it from resolv.conf inherits the systemd-resolved-stub defect.
	Resolvers []string

	// JailerPath and ExecPath are the VMM's binaries; ChrootBase and NetNSDir
	// are its filesystem roots.
	JailerPath string
	ExecPath   string
	ChrootBase string
	NetNSDir   string

	// FirewallBackend is the `firewall-backend` setting: "iptables", "nft", or
	// "" / "auto" to probe the host. It is carried through unchanged — the
	// network adapter's egress slice owns the probe and the preference.
	FirewallBackend string

	// RunUID and RunGID are ONE value used for the jailer's --uid/--gid, the
	// Firecracker run uid/gid and the TAP's owner.
	RunUID uint32
	RunGID uint32

	// NoFileLimit is the jailer's derived RLIMIT_NOFILE, as the "no-file=<n>"
	// resource-limit string the runtime adapter takes.
	NoFileLimit string
}

// RealAdapters constructs the host-backed ports.
//
// The same *artifacts.Store fills both the artifact port and the snapshot store
// (an explicit snapshot is a reflink into the same tree), and the same
// *kata.Agent fills both the lifecycle agent port and the streaming port, so one
// dialler and one exec counter serve the buffered and the streamed paths.
func RealAdapters(c RealConfig) (Adapters, error) {
	store, err := artifacts.New(artifacts.Config{
		Root:            c.ArtifactsRoot,
		KernelPath:      c.KernelPath,
		GuestRootFSPath: c.GuestRootFSPath,
		UserGroupPolicy: c.UserGroupPolicy,
		Resolvers:       c.Resolvers,
	})
	if err != nil {
		return Adapters{}, fmt.Errorf("construct the artifact store: %w", err)
	}

	fc, err := firecracker.New(firecracker.Config{
		JailerPath:    c.JailerPath,
		ExecPath:      c.ExecPath,
		ChrootBase:    c.ChrootBase,
		NetNSDir:      c.NetNSDir,
		RunUID:        c.RunUID,
		RunGID:        c.RunGID,
		ResourceLimit: c.NoFileLimit,
		Cgroup:        firecracker.SelfCgroupConfig(),
	})
	if err != nil {
		return Adapters{}, fmt.Errorf("construct the firecracker runtime: %w", err)
	}

	net, err := network.New(network.Config{
		// The TAP is created owned by RunUID because the kernel grants
		// TUNSETIFF to an unprivileged caller only when the device's owner uid
		// matches its euid. This MUST be the jailer's --uid, which is why it is
		// the same field the runtime was given.
		VMMUID:   c.RunUID,
		VMMGID:   c.RunGID,
		NetNSDir: c.NetNSDir,
		// The frontend the operator configured, or the probe when it is auto.
		FirewallBackend: c.FirewallBackend,
		// ExecRunner is the production process seam; a test substitutes it by
		// constructing the adapter itself.
		Runner: network.ExecRunner{},
	})
	if err != nil {
		return Adapters{}, fmt.Errorf("construct the network adapter: %w", err)
	}

	agent := kata.NewAgent(0)
	return Adapters{
		Runtime: fc,
		Network: net,
		Store:   store,
		Agent:   agent,
		// The same store implements the snapshot store port.
		Snapshots: store,
		// The same agent serves the streaming port.
		StreamAgent: agent,
		IDs:         NewRandomIDs(),
	}, nil
}

// RandomIDs is the real backend's production ID generator. IDs are random,
// not sequential: a restarted daemon must not reuse sb-1/snap-1 names that a
// surviving artifact directory or netns could collide with.
// crypto/rand.Text returns 26 base32 characters (A-Z, 2-7); the first 16 keep
// "sb-"+16=19 <= MaxSandboxIDLen(32) and satisfy [A-Za-z0-9.-].
type RandomIDs struct{}

func NewRandomIDs() *RandomIDs { return &RandomIDs{} }

func (RandomIDs) NewID() string         { return "sb-" + rand.Text()[:16] }
func (RandomIDs) NewSnapshotID() string { return "snap-" + rand.Text()[:16] }

var _ sandbox.IDGenerator = (*RandomIDs)(nil)

// NoFileLimitString is the runtime adapter's resource-limit spelling of a
// descriptor count: "no-file=<n>". It lives here so the daemon and the spike
// cannot spell it two ways.
func NoFileLimitString(n uint64) string {
	return fmt.Sprintf("no-file=%d", n)
}
