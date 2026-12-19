// Package network implements ports.Network with the netns + TAP setup proven by
// demo/jailer-net/run.sh.
//
// Every command, argument and its order is copied from that script, and where a
// value is not obvious the line that fixes it is cited. The script is the
// authority: it produced a live boot with guest→host and host→guest ICMP
// (0.207/0.267/0.328 ms and 0.147/0.192/0.238 ms on a real privileged run).
//
// THE DEMO INSTALLS NO NAT RULES. run.sh:466-486 is the whole network setup --
// netns, TAP, address, link up, loopback up -- and there is no iptables, nft,
// sysctl or forwarding command anywhere in it. That is correct for the proven
// topology: a /30 puts the host at .1 and the guest at .2 on one segment, so
// the two directions the demo checks (STEP5 host→guest, STEP6 guest→host,
// run.sh:852-895) need no forwarding. The guest has no egress and the demo never
// claims it has. This package therefore adds none: inventing forwarding here
// would make the code claim an authority the demo does not give it.
//
// CARRIER IS NOT OBSERVED HERE. A TAP has NO carrier until a process holds its
// tun fd: `ip tuntap add` creates the interface administratively UP, and
// LOWER_UP appears only once something opens /dev/net/tun and attaches, which
// in this architecture is the VMM at boot. ports.Network.Attach runs BEFORE
// ports.Runtime.Boot (app/create.go:124 then :134), so a LOWER_UP poll inside
// Attach can never succeed -- it is a guaranteed timeout, not a slow path.
//
// run.sh polls for LOWER_UP only after the VMM is spawned (run.sh:687-707),
// and that is where it belongs. ports.Network declares no post-boot step and
// nothing in the application layer would call one, so this adapter does not
// poll at all: waiting for carrier is the boot-then-readiness orchestrator's
// job. What Attach must get right is the precondition the poll checks --
// attaching to a TAP owned by the wrong uid fails with EPERM inside the VMM and
// produces exactly the no-carrier guest this poll would have caught late.
package network

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// The topology. The SHAPE of the /30 is the demo's (demo/jailer-net/run.sh),
// but its ADDRESSES are per sandbox — see subnetFor:
//
//	run.sh:482 ip addr add "$HOST_IP/30" dev "$TAP"
//	run.sh:854 A /30 has exactly two usable addresses
//
// The demo's own literals (HOST_IP=10.0.0.1, GUEST_IP=10.0.0.2, run.sh:58-59)
// are deliberately NOT reused here. They were the original defect: every
// sandbox took the same 10.0.0.0/30, and although a network namespace is its
// own address space, the HOST's route to that /30 is keyed by address prefix,
// not by device. With two sandboxes alive `ip route add 10.0.0.0/30 dev vh-*`
// had two candidates for one prefix, the kernel picked one, and replies for the
// other sandbox were delivered into the wrong veth and dropped with no counter
// anywhere. Measured with `ip neigh` on a live host:
//
//	10.0.1.1 dev vh-netns-sb-1 lladdr ce:ba:ab:02:44:ba STALE
//	10.0.1.1 dev vh-netns-sb-2 lladdr 46:3c:8d:b9:0b:97 STALE
//	10.0.0.2 dev vh-netns-sb-1 INCOMPLETE
//
// prefixLen stays a constant: every sandbox is a /30, only the /30 differs.
const prefixLen = 30

// defaultNetNSDir is where `ip netns` keeps its handles and where the jailer's
// --netns argument points (run.sh:574).
const defaultNetNSDir = "/var/run/netns"

// TapNameMaxLen is IFNAMSIZ minus the NUL: a TAP name is 15 bytes at most.
// Longer names are silently truncated by the kernel in some paths and rejected
// in others (run.sh:53-55).
const TapNameMaxLen = 15

// Poll defaults. Carrier appears only once the VMM holds the tap fd, so the
// budget has to outlast a boot; it is bounded so a link that never carries is a
// named error rather than a hang.
const (
	defaultCarrierTimeout = 5 * time.Second
	defaultPollInterval   = 100 * time.Millisecond
)

var (
	// ErrInvalidConfig is returned by New for a configuration that could not
	// work, and wrapped by validatePrefix.
	ErrInvalidConfig = errors.New("network: invalid configuration")
	// ErrNetNSCreate is the netns creation failure. It is separate from the
	// carrier failure because the causes and the fixes are unrelated: this one
	// is a permission or module problem, the other is a VMM that never
	// attached.
	ErrNetNSCreate = errors.New("network: create network namespace")
	// ErrCarrierTimeout is returned when the TAP never reports LOWER_UP.
	//
	// LOWER_UP, not UP: a TAP we set up ourselves reports UP from that moment,
	// and "LOWER_UP" contains "UP", so a check for UP both proves nothing and
	// cannot fail (run.sh:690-696). LOWER_UP is set only while a process holds
	// the tun fd (run.sh:704-707), which is exactly "the VMM opened the NIC".
	ErrCarrierTimeout = errors.New("network: TAP carrier never came up")
	// ErrNoFirewallTool is returned by Egress when the host has neither
	// iptables nor nft.
	//
	// It is a named error rather than a skipped step because a sandbox with no
	// NAT has no egress while looking perfectly healthy from the outside: the
	// guest boots, the agent answers, every command runs, and only traffic
	// that leaves the /30 fails. Naming the tool is what makes the fix
	// obvious.
	ErrNoFirewallTool = errors.New("network: no firewall tool for NAT")
	// ErrEgress is the wrapper for a failed egress step other than the missing
	// tool, so a caller can tell "the host cannot NAT" from "the netns is
	// wrong".
	ErrEgress = errors.New("network: wire sandbox egress")
	// ErrSubnetCollision is returned by Egress when the /30 derived for this
	// sandbox is already routed on ANOTHER device, i.e. another live sandbox
	// hashed to the same slot.
	//
	// It WRAPS ErrEgress: a caller that only knows the generic "the host cannot
	// wire this sandbox's egress" value must still see this as one of those
	// failures, and only a more specific caller should branch on the collision
	// itself. A sibling value would make errors.Is(err, ErrEgress) false and the
	// two failures indistinguishable to the coarser caller.
	//
	// It is a typed error rather than a warning because sharing the subnet IS
	// the original defect: the host route is keyed by address prefix, so two
	// sandboxes on one /30 cannot both receive replies, and neither one fails
	// loudly. Refusing the second sandbox is the only outcome that cannot be
	// silently wrong — and because NetworkIDs are control-plane-chosen, the
	// operator's fix (re-id the sandbox) is available.
	ErrSubnetCollision = fmt.Errorf("%w: sandbox subnet already in use", ErrEgress)
)

// FirewallTool writes the NAT rules for one sandbox. The two implementations
// are the only place iptables and nft differ; everything above them is the
// same sequence.
type FirewallTool interface {
	// Uplink returns the host interface carrying the default route. It is read
	// per call rather than configured, so a host that switches uplink does not
	// keep a stale rule on the old device.
	Uplink(ctx context.Context, run func(ctx context.Context, argv []string) ([]byte, error)) (string, error)
	// AddMasquerade installs the SNAT rule for subnet on uplink.
	AddMasquerade(ctx context.Context, run func(ctx context.Context, argv []string) ([]byte, error), subnet, uplink string) error
	// DelMasquerade removes it. It must tolerate a rule that is already gone.
	DelMasquerade(ctx context.Context, run func(ctx context.Context, argv []string) ([]byte, error), subnet, uplink string) error
	// AddForwardAccept lets subnet traverse the FORWARD chain in BOTH
	// directions, and must not stack a duplicate on a repeated call.
	//
	// This is separate from the masquerade rule because it is a different
	// table and a different decision: the NAT rule rewrites the source address
	// as the packet leaves, but the packet must first be PERMITTED to be
	// forwarded at all, and a denied packet never reaches POSTROUTING. A host
	// running a container engine has FORWARD policy DROP with the engine's own
	// chains at the top, so without this both directions are dropped while
	// every address, route and forwarding flag is correct.
	//
	// BOTH directions, because they are two different packets: -s matches the
	// outbound packet and -d matches the reply.
	AddForwardAccept(ctx context.Context, run func(ctx context.Context, argv []string) ([]byte, error), subnet string) error
	// DelForwardAccept removes them. It must tolerate rules that are already
	// gone, for the same reason DelMasquerade must.
	DelForwardAccept(ctx context.Context, run func(ctx context.Context, argv []string) ([]byte, error), subnet string) error
	// Name is the tool's executable name, for error messages.
	Name() string
}

// Runner executes one external command and returns its stdout.
//
// It is the package's only process seam. Nothing here reaches for os/exec
// directly except ExecRunner, so the whole sequence is testable without root,
// without /dev/net/tun and without creating a single namespace.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout []byte, err error)
}

// ExecRunner is the production Runner: exec.CommandContext, with stderr
// captured so a failure can name what the command said.
type ExecRunner struct{}

// Run executes name args... and returns stdout. A non-zero exit is a
// *CmdError carrying the command, the exit code and stderr.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return out, &CmdError{Cmd: append([]string{name}, args...), Code: code, Stderr: stderr.String(), Err: err}
	}
	return out, nil
}

// CmdError is a failed command: the argv that ran, its exit code, its stderr
// and the underlying error. It exists so a caller can tell a netns failure from
// a TAP failure by what the command said, not by a bare "failed".
type CmdError struct {
	Cmd    []string
	Code   int
	Stderr string
	Err    error
}

// Command returns the argv as one line, in the shape it was invoked.
func (e *CmdError) Command() string { return strings.Join(e.Cmd, " ") }

func (e *CmdError) Error() string {
	msg := fmt.Sprintf("command %q exited %d", e.Command(), e.Code)
	if s := strings.TrimSpace(e.Stderr); s != "" {
		msg += ": " + s
	}
	return msg
}

func (e *CmdError) Unwrap() error { return e.Err }

// Config is the adapter's configuration. It holds no package-level state.
type Config struct {
	// Runner executes every command. Required. Production passes ExecRunner{};
	// tests pass a recorder.
	Runner Runner
	// NetNSDir holds the namespace handles. `ip netns` resolves it itself, so
	// this adapter only needs it to derive the handle path and to report it;
	// the jailer is handed the same directory (run.sh:574,
	// firecracker.Config.NetNSDir).
	NetNSDir string
	// VMMUID and VMMGID are the uid/gid the VMM runs as — the same values the
	// jailer is given as --uid/--gid (run.sh:571-572,60-61). The TAP is created
	// owned by VMMUID because the kernel grants TUNSETIFF to an unprivileged
	// caller only when the device's owner uid matches its euid (run.sh:475-479).
	VMMUID uint32
	VMMGID uint32
	// CarrierTimeout bounds the LOWER_UP poll. Zero means 5s.
	CarrierTimeout time.Duration
	// PollInterval is the gap between link observations. Zero means 100ms.
	PollInterval time.Duration
	// LookPath finds a firewall executable. Zero means exec.LookPath; it is a
	// seam so a test can pin which tools a host has without installing any.
	LookPath func(name string) (string, error)
	// Namespaces reads namespace identities for ReconcileNetNS. Zero means
	// procNetNSInspector, which stats the real <NetNSDir> and /proc; a test
	// supplies a fake so the reconcile never depends on the host's namespaces.
	Namespaces NetNSInspector
}

// Network implements ports.Network.
type Network struct {
	cfg Config
}

var _ ports.Network = (*Network)(nil)

// New validates cfg and returns the adapter. It runs nothing: a constructor
// that probed the host would turn a configuration problem into a create
// problem.
func New(cfg Config) (*Network, error) {
	if cfg.Runner == nil {
		return nil, fmt.Errorf("%w: no command runner", ErrInvalidConfig)
	}
	if cfg.NetNSDir == "" {
		cfg.NetNSDir = defaultNetNSDir
	}
	if !filepath.IsAbs(cfg.NetNSDir) {
		return nil, fmt.Errorf("%w: netns dir %q is not absolute", ErrInvalidConfig, cfg.NetNSDir)
	}
	if cfg.CarrierTimeout <= 0 {
		cfg.CarrierTimeout = defaultCarrierTimeout
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = defaultPollInterval
	}
	if cfg.LookPath == nil {
		cfg.LookPath = exec.LookPath
	}
	if cfg.Namespaces == nil {
		cfg.Namespaces = procNetNSInspector{}
	}
	return &Network{cfg: cfg}, nil
}

// validatePrefix rejects anything but the proven /30.
func validatePrefix(p int) error {
	if p != prefixLen {
		return fmt.Errorf("%w: prefix length %d is not /%d: a /%d is the proven topology (host .1, guest .2)", ErrInvalidConfig, p, prefixLen, prefixLen)
	}
	return nil
}

// netnsName is the namespace identity for a sandbox. It is the NetworkID the
// attachment reports, which the jailer resolves as <NetNSDir>/<NetworkID>
// (run.sh:574).
//
// The name is at most TapNameMaxLen bytes because the TAP name derived from the
// same id must fit IFNAMSIZ (run.sh:53-55).
func netnsName(sandboxID string) string {
	return fitName("netns-", sandboxID)
}

// tapName is the TAP for a sandbox: at most TapNameMaxLen bytes.
func tapName(sandboxID string) string {
	return fitName("tap-", sandboxID)
}

// fitName builds prefix+sandboxID, cutting it to TapNameMaxLen WITHOUT losing
// identity.
//
// The previous implementation truncated the joined string, which kept only the
// first 9 (netns-) or 11 (tap-) characters of the id. Two sandboxes whose ids
// agreed for that many characters then shared a namespace AND a TAP name, so
// `ip netns add` failed for the second and Attach's cleanup (network.go cleanup,
// Attach's error path) ran `ip netns del` / `ip link del` on the FIRST sandbox's
// live namespace and device.
//
// The fix keeps the name readable when it already fits (the common case, and
// what makes `ip netns list` usable) and otherwise keeps as much of the id as
// the budget allows and appends a short hash of the FULL id. Two ids that differ
// anywhere — including only after the truncation point — therefore produce
// different suffixes, and the same id always produces the same name.
//
// The hash goes at the END so the human-readable part stays a prefix, and the
// separator is '_', which is not in the alphabet of the prefix ("netns-", "tap-")
// and cannot be confused with the '-' inside a sandbox id.
func fitName(prefix, sandboxID string) string {
	if len(prefix)+len(sandboxID) <= TapNameMaxLen {
		return prefix + sandboxID
	}
	suffix := hashSuffix(sandboxID)
	keep := TapNameMaxLen - len(prefix) - len(suffix) - 1
	if keep < 0 {
		return prefix + suffix
	}
	if keep > len(sandboxID) {
		keep = len(sandboxID)
	}
	return prefix + sandboxID[:keep] + "_" + suffix
}

// hashSuffix is a short deterministic digest of the FULL sandbox id.
//
// Nine hex characters (36 bits) is far more than a control plane needs to keep
// a handful of concurrent sandboxes apart, and it is the same width the demo
// pipeline uses for its short hashes. It is derived from the id alone — no
// process state, no counter — so Attach and Detach agree after a restart.
func hashSuffix(sandboxID string) string {
	sum := sha256.Sum256([]byte(sandboxID))
	return hex.EncodeToString(sum[:5])[:hashSuffixLen]
}

// hashSuffixLen is how many hex characters of the digest are appended.
const hashSuffixLen = 9

// netnsPath is where `ip netns` keeps the handle for name.
func (n *Network) netnsPath(name string) string { return filepath.Join(n.cfg.NetNSDir, name) }

// subnetPool is the address space every sandbox /30 is drawn from:
// 10.64.0.0/10, i.e. 10.64.0.0 - 10.127.255.255.
//
// WHY THIS RANGE:
//   - Private (RFC 1918). A sandbox address must never be a real destination on
//     the internet, or traffic that escaped the host route would be aimed at a
//     third party.
//   - 4,194,304 addresses = 1,048,576 /30s, so a hash collision is rare (and
//     detected when it happens, see Egress) while the pool is far larger than
//     any host's concurrent sandbox count.
//   - It does not overlap what this host's stack already owns: the uplink is
//     192.168.1.0/24, Docker's default address pools are 172.17.0.0/16 through
//     172.22.0.0/16, and link-local is 169.254.0.0/16. It also moves off
//     10.0.0.0/8's first /16, which is where container bridges and the demo
//     itself already sit.
//
// It is a starting choice, not a permanent one: changing the pool changes
// every sandbox's address, which is safe only because nothing outside the
// attachment (the guest learns its own address from kata, the host learns the
// route from Egress) has one baked in.
const subnetPool = "10.64.0.0/10"

// sandboxSubnet is one sandbox's private addressing, derived from its
// NetworkID. Both /30s are in subnetPool and are unique to the sandbox.
type sandboxSubnet struct {
	// HostIP is the TAP's address INSIDE the netns: the guest's gateway.
	HostIP string
	// GuestIP is the guest's address on the TAP.
	GuestIP string
	// HostNet is the network address of the TAP segment ("a.b.c.0/30"): the
	// segment the GUEST is on, so it is the network the HOST ROUTE and the
	// FIREWALL MATCHES must use. It is GuestIP & /30 — HostIP is one below
	// GuestIP and is the TAP's address INSIDE the netns, so parsing it names
	// the same /30 either way.
	HostNet string
	// GuestNet is the network address of the VETH segment. It is a second /30
	// because the veth pair is a second point-to-point link: the TAP serves the
	// guest and has no uplink, so the host end of the pair is addressed
	// separately.
	//
	// NOT the guest's network, despite the field's name. It contains
	// NetnsVethIP and HostVethIP and nothing else; no forwarded packet ever
	// carries a source or destination on it. Using it as the MASQUERADE or
	// FORWARD match is the defect that dropped every guest packet — see
	// guestRoutePrefix.
	GuestNet string
	// HostVethIP is the address on the HOST end of the veth pair.
	HostVethIP string
	// NetnsVethIP is the address on the end that stays inside the namespace.
	// It is the namespace's next hop, so it must exist: leaving it unaddressed
	// made the namespace answer "Network unreachable" for every guest packet.
	NetnsVethIP string
}

// subnetFor returns the /30s sandboxID uses, deterministically.
//
// It mirrors macForSandbox: a SHA-256 of the id, taken a byte at a time, with
// no process state and no counter, so Egress, a retried Egress, and a Detach
// after a restart all agree on the same addresses.
//
// A sandbox takes TWO consecutive /30s (the TAP segment and the veth segment),
// so the pool's 2^22 addresses are 2^19 slots of 8 addresses, and the index is
// 19 bits. Taking an index wider than that would run past the end of the /10;
// taking a narrower one (15 bits, as this did) makes three quarters of the pool
// unallocatable with no error to show for it.
//
// Two ids CAN land on the same slot — that is not prevented here, because a
// pure function cannot see what else is live — so Egress probes for the
// collision and refuses rather than sharing a subnet (ErrSubnetCollision).
func subnetFor(sandboxID string) (sandboxSubnet, error) {
	_, pool, err := net.ParseCIDR(subnetPool)
	if err != nil {
		return sandboxSubnet{}, fmt.Errorf("%w: subnet pool %q: %w", ErrEgress, subnetPool, err)
	}
	idx := slotFor(sandboxID)

	base := pool.IP.To4()
	if base == nil {
		return sandboxSubnet{}, fmt.Errorf("%w: subnet pool %q is not IPv4", ErrEgress, subnetPool)
	}
	first := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3])
	first += idx * 8 // 8 addresses = two /30s

	quad := func(off uint32) string {
		n := first + off
		return fmt.Sprintf("%d.%d.%d.%d", byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
	return sandboxSubnet{
		HostIP:      quad(1),
		GuestIP:     quad(2),
		HostNet:     quad(0) + "/" + itoa(prefixLen),
		GuestNet:    quad(4) + "/" + itoa(prefixLen),
		HostVethIP:  quad(6),
		NetnsVethIP: quad(5),
	}, nil
}

// slotFor is the slot index a NetworkID hashes to: 19 bits, because the pool
// holds 2^22/2^3 = 2^19 slots of 8 addresses. It is separate from the address
// arithmetic so the collision fixture can find two ids sharing a slot without
// depending on how a slot becomes an address.
//
// It mirrors macForSandbox's style — SHA-256 of the id, no process state — and
// mixes bytes 0..2 so all 19 bits are used rather than the low bits of one byte:
//
//	sum[0]<<11 | sum[1]<<3 | sum[2]>>5
//
// The previous form took 15 bits (sum[0]<<7 | sum[1]>>1 & 0x7fff), which reaches
// only 10.64.0.0-10.67.255.255: three quarters of subnetPool was unallocatable
// and the collision rate was 16x the pool's size implies. TestSlotForLiteralVectors
// and TestSlotForUsesTheWholePool pin the width.
func slotFor(sandboxID string) uint32 {
	sum := sha256.Sum256([]byte(sandboxID))
	return (uint32(sum[0])<<11 | uint32(sum[1])<<3 | uint32(sum[2])>>5) & 0x7ffff
}

// Attach implements ports.Network.
//
// The order is the demo's, and it is not free to change: the TAP lives inside
// the namespace, so the namespace must exist first; the address needs the
// device; the link can only be brought up after it exists; and carrier can only
// be observed after the link is up.
//
//	run.sh:468  ip netns add "$NETNS"
//	run.sh:480  ip netns exec "$NETNS" ip tuntap add "$TAP" mode tap user "$RUN_UID"
//	run.sh:482  ip netns exec "$NETNS" ip addr add "$HOST_IP/30" dev "$TAP"
//	run.sh:484  ip netns exec "$NETNS" ip link set "$TAP" up
//	run.sh:485  ip netns exec "$NETNS" ip link set lo up
//
// It returns as soon as the link is administratively up. It does NOT wait for
// carrier: LOWER_UP requires a holder of the tun fd, that holder is the VMM, and
// the VMM has not been started yet when Attach runs (see the package comment).
// A failure at any step removes what it created, so a half-built attachment is
// never handed back.
func (n *Network) Attach(ctx context.Context, sandboxID string) (ports.Attachment, error) {
	if err := validatePrefix(prefixLen); err != nil {
		return domain.Attachment{}, err
	}
	if sandboxID == "" {
		return domain.Attachment{}, fmt.Errorf("%w: empty sandbox id", ErrInvalidConfig)
	}

	name := netnsName(sandboxID)
	tap := tapName(sandboxID)
	// The addresses are THIS sandbox's, not a shared constant: see subnetFor.
	// The TAP's address is the guest's gateway, so it travels with the
	// attachment's prefix and the kata payload derives the gateway from it.
	subnet, err := subnetFor(name)
	if err != nil {
		return domain.Attachment{}, err
	}
	att := domain.Attachment{
		NetworkID: name,
		TAP:       tap,
		IP:        subnet.GuestIP,
		PrefixLen: prefixLen,
		// The guest MAC: it reaches fc.json as guest_mac (run.sh:428) and the
		// kata UpdateInterface payload as HwAddr. It is not a host address.
		MAC: macForSandbox(sandboxID),
	}

	steps := []struct {
		wrap error
		cmd  []string
	}{
		{wrap: nil, cmd: []string{"ip", "netns", "exec", name, "ip", "tuntap", "add", tap, "mode", "tap", "user", uitoa(n.cfg.VMMUID)}}, // run.sh:480
		{wrap: nil, cmd: []string{"ip", "netns", "exec", name, "ip", "addr", "add", subnet.HostIP + "/" + itoa(prefixLen), "dev", tap}}, // run.sh:482
		{wrap: nil, cmd: []string{"ip", "netns", "exec", name, "ip", "link", "set", tap, "up"}},                                         // run.sh:484
		{wrap: nil, cmd: []string{"ip", "netns", "exec", name, "ip", "link", "set", "lo", "up"}},                                        // run.sh:485
	}

	// THE NAMESPACE CREATION IS DELIBERATELY NOT IN `steps`, and the boolean it
	// sets is what the failure path below must consult. `ip netns add` fails
	// EEXIST when a handle of this name already exists — which, because the id
	// and therefore the name restart at sb-1 on every daemon process while
	// <NetNSDir> survives a restart, is the MOMENT a previous daemon's namespace
	// is still there. That namespace is BY DEFINITION not this call's, and it may
	// be LIVE (a surviving VMM of the previous daemon); deleting it is the
	// live-namespace steal fitName's doc comment records as previously fixed
	// (network.go:304-312). So cleanup deletes the namespace only when this
	// Attach created it.
	createdNS := false
	if _, err := n.run(ctx, []string{"ip", "netns", "add", name}); err != nil { // run.sh:468
		n.cleanup(ctx, name, tap, false)
		return domain.Attachment{}, fmt.Errorf("%w: %w%s", ErrNetNSCreate, err, alreadyExistsNote(err))
	}
	createdNS = true

	for _, s := range steps {
		if _, err := n.run(ctx, s.cmd); err != nil {
			// The namespace exists by now — this call created it — and an
			// attachment nobody was told about is one nobody will Detach.
			n.cleanup(ctx, name, tap, createdNS)
			if s.wrap != nil {
				return domain.Attachment{}, fmt.Errorf("%w: %w", s.wrap, err)
			}
			return domain.Attachment{}, fmt.Errorf("%w: %w", ErrInvalidConfig, err)
		}
	}

	return att, nil
}

// alreadyExistsNote names the EEXIST case plainly, or returns "" for anything
// else.
//
// It is a NOTE appended to the ErrNetNSCreate wrap rather than a replacement for
// it: an EEXIST means "a namespace with this name already exists", and since the
// name is derived from the sandbox id alone, the holder is either a previous
// daemon's surviving namespace or a startup reconcile that did not run. Saying so
// is the difference between an operator who looks at `ip netns list` and one who
// reinstalls the host.
func alreadyExistsNote(err error) string {
	if !isNamespaceExists(err) {
		return ""
	}
	return ": a namespace with this name already exists and is not managed by this create"
}

// isNamespaceExists recognises the kernel/iproute2 EEXIST answer to `ip netns
// add`, which is the ONE netns error that means "the name is taken".
//
// It is the opposite question to isAlreadyGone, and they are deliberately
// separate functions: isAlreadyGone asks "was this already absent" and is used on
// DELETION (where absence is success), while this asks "is something already
// there" and is used on CREATION (where existence is a refusal that must not be
// cleaned up). Folding "File exists" into isAlreadyGone would make Detach treat a
// LIVE namespace as successfully removed and report success while doing nothing.
func isNamespaceExists(err error) bool {
	var ce *CmdError
	if errors.As(err, &ce) {
		return strings.Contains(strings.ToLower(ce.Stderr), "file exists")
	}
	// A runner that reports only a message (a recorder, a shim) is recognised by
	// the same phrase.
	return strings.Contains(strings.ToLower(err.Error()), "file exists")
}

// cleanupTimeout bounds a teardown that runs on a context detached from its
// caller: every step is a single ip(8) invocation, so this is far past the time
// any of them needs, and small enough that a wedged command fails the cleanup
// rather than hanging a daemon shutdown.
const cleanupTimeout = 30 * time.Second

// detached returns ctx without the caller's cancellation, bounded by
// cleanupTimeout. Cleanup paths use it so they still run when the request that
// caused them was cancelled (see Detach and cleanup).
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}

// run executes one argv through the runner.
func (n *Network) run(ctx context.Context, argv []string) ([]byte, error) {
	out, err := n.cfg.Runner.Run(ctx, argv[0], argv[1:]...)
	if err != nil {
		// A runner may return a bare error (the recorder does); wrap it so the
		// command is always named.
		var ce *CmdError
		if !errors.As(err, &ce) {
			return out, &CmdError{Cmd: argv, Code: -1, Err: err, Stderr: err.Error()}
		}
		return out, err
	}
	return out, nil
}

// Carrier waits for LOWER_UP on the TAP named by att (run.sh:701-707), and
// returns ErrCarrierTimeout when it does not appear within the configured
// budget.
//
// THIS IS A POST-BOOT STEP, NOT PART OF Attach. A TAP has no carrier until a
// process holds its tun fd; that process is the VMM, and Attach runs before it
// (ports.Network.Carrier states the same contract; app/create.go calls this
// after Runtime.Boot returned). Calling this before Boot can only time out.
//
// It reads the ADMINISTRATIVE flag list between '<' and '>', exactly as the
// demo's own parser does (run.sh:503-508), because that is where both UP and
// LOWER_UP live. It never reads operstate: a TAP reports DOWN/NO-CARRIER until
// a process holds its tun fd, so an operstate assertion is a guaranteed false
// failure (run.sh:491-497). And it matches LOWER_UP as a whole flag, never as a
// substring of the flag list: "LOWER_UP" contains "UP", so a substring check
// for UP would both prove nothing and be unable to fail.
func (n *Network) Carrier(ctx context.Context, att ports.Attachment) error {
	deadline := time.Now().Add(n.cfg.CarrierTimeout)
	var lastFlags string
	for {
		out, err := n.run(ctx, []string{"ip", "netns", "exec", att.NetworkID, "ip", "-o", "link", "show", "dev", att.TAP})
		if err != nil {
			return fmt.Errorf("%w: observing %s: %w", ErrCarrierTimeout, att.TAP, err)
		}
		lastFlags = linkFlags(out)
		if hasFlag(lastFlags, "LOWER_UP") {
			return nil
		}
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: waiting for %s: %w", ErrCarrierTimeout, att.TAP, ctx.Err())
		case <-time.After(n.cfg.PollInterval):
		}
	}
	return fmt.Errorf("%w: %s reported flags %q after %s; LOWER_UP is set only while a process holds the tun fd, so the VMM did not attach to the NIC",
		ErrCarrierTimeout, att.TAP, lastFlags, n.cfg.CarrierTimeout)
}

// linkFlags extracts the flag list `ip -o link show` prints between the first
// '<' and the following '>' (run.sh:503-504).
func linkFlags(out []byte) string {
	s := string(out)
	i := strings.IndexByte(s, '<')
	if i < 0 {
		return ""
	}
	rest := s[i+1:]
	if j := strings.IndexByte(rest, '>'); j >= 0 {
		return rest[:j]
	}
	return rest
}

// hasFlag reports whether the comma-separated flag list contains want as a
// whole flag, and never as a substring of another. This is what makes LOWER_UP
// and UP distinguishable: a bare strings.Contains(flags, "UP") would accept a
// link that only has LOWER_UP as well.
func hasFlag(flags, want string) bool {
	for _, f := range strings.Split(flags, ",") {
		if f == want {
			return true
		}
	}
	return false
}

// Detach implements ports.Network.
//
// The order is the demo's cleanup, and it must not be inverted: deleting the
// namespace destroys the TAP inside it (run.sh:204-205), so the TAP deletion is
// a best-effort sweep for a device that leaked into the root namespace, not a
// required step.
//
//	run.sh:203  ip netns del "$NETNS"
//	run.sh:206  ip link del "$TAP"
//
// It is safe to call twice and for a namespace that never existed or is already
// gone: those failures are recognised and ignored, while anything else is
// reported so a genuinely stuck namespace does not look detached.
func (n *Network) Detach(ctx context.Context, att ports.Attachment) error {
	if att.NetworkID == "" && att.TAP == "" {
		// Nothing was ever created, so nothing can be removed. This is the
		// zero Attachment a failed Attach returns.
		return nil
	}
	// Detach is compensation, and it is often called from a request whose context
	// the caller has already cancelled (a stop issued after the client gave up).
	// The production runner is exec.CommandContext, which refuses to start once
	// ctx is done, so forwarding the caller's context here would make a cancelled
	// stop leave the namespace, the TAP and the veth behind. Run the teardown on a
	// detached context bounded by a fixed budget instead.
	ctx, cancel := detached(ctx)
	defer cancel()
	var errs []error
	name := att.NetworkID
	if name == "" {
		name = netnsName(att.TAP)
	}
	// The NAT rule goes first: it lives in the ROOT namespace and would
	// survive `ip netns del`, so removing it afterwards would leave it behind.
	n.detachRule(ctx, att, &errs)
	if _, err := n.run(ctx, []string{"ip", "netns", "del", name}); err != nil && !isAlreadyGone(err) { // run.sh:203
		errs = append(errs, fmt.Errorf("network: delete namespace %s: %w", name, err))
	}
	// The veth goes AFTER the namespace: deleting the namespace takes the
	// in-namespace end with it, so the host end is the one that still has work
	// to do, and deleting it first would leave the peer dangling.
	//
	// The HOST ROUTE to the guest subnet goes before the device it names: a
	// route to a deleted device is not reliably cleaned up by every kernel, and
	// a stale route is a silent blackhole for whichever sandbox next derives
	// that /30.
	if att.HostPeer != "" {
		n.deleteHostRoute(ctx, att, att.HostPeer, &errs)
		n.deleteHostVeth(ctx, att.HostPeer, &errs)
	}
	if att.TAP != "" {
		if _, err := n.run(ctx, []string{"ip", "link", "del", att.TAP}); err != nil && !isAlreadyGone(err) { // run.sh:206
			errs = append(errs, fmt.Errorf("network: delete TAP %s: %w", att.TAP, err))
		}
	}
	return errors.Join(errs...)
}

// cleanup removes a half-built attachment, best effort. Attach's own failure is
// the one the caller needs, so cleanup errors are not reported.
//
// createdNS is whether THIS Attach ran a successful `ip netns add`. When it is
// false the namespace belongs to somebody else — `ip netns add` failed EEXIST
// against a handle that survived a restart, possibly naming a LIVE namespace —
// and it must not be deleted. The TAP is still deleted: `ip link del` on a name
// this call never created fails with "Cannot find device", which is harmless, and
// a failed create after a successful `ip tuntap add` does leave a TAP to remove.
func (n *Network) cleanup(ctx context.Context, name, tap string, createdNS bool) {
	// Cleanup must not be skipped because the caller gave up: a create whose
	// request was cancelled has still created a namespace, and nobody received an
	// attachment, so nothing else will remove it.
	ctx, cancel := detached(ctx)
	defer cancel()
	if createdNS {
		_, _ = n.cfg.Runner.Run(ctx, "ip", "netns", "del", name)
	}
	_, _ = n.cfg.Runner.Run(ctx, "ip", "link", "del", tap)
}

// isAlreadyGone recognises the errors the kernel returns for a namespace or
// device that is not there, which are the expected outcome of a second Detach.
func isAlreadyGone(err error) bool {
	var ce *CmdError
	if errors.As(err, &ce) {
		msg := strings.ToLower(ce.Stderr)
		if strings.Contains(msg, "no such file or directory") ||
			strings.Contains(msg, "cannot remove namespace file") ||
			strings.Contains(msg, "cannot find device") ||
			strings.Contains(msg, "no such device") {
			return true
		}
	}
	// A runner that reports only a message (a recorder, a shim) is recognised
	// by the same phrases.
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such file or directory") ||
		strings.Contains(msg, "cannot find device") ||
		strings.Contains(msg, "no such device")
}

// macForSandbox is the guest hardware address for sandboxID. It is
// deterministic so a test can predict it, and its first octet carries the
// locally-administered bit (0x02) so it can never collide with a vendor OUI.
//
// The demo pins aa:fc:00:00:00:01 (run.sh:57) for its single VM; that literal
// cannot be reused here because every sandbox in a control plane is addressed
// at once, so the same locally-administered convention is generated per id.
// The output is the six-octet lower-case colon form domain.Attachment requires.
func macForSandbox(sandboxID string) string {
	sum := sha256.Sum256([]byte(sandboxID))
	return fmt.Sprintf("02:fc:%02x:%02x:%02x:%02x", sum[0], sum[1], sum[2], sum[3])
}

// itoa is strconv.Itoa without the import, kept so the command table reads as
// the argv it is.
func itoa(n int) string { return uitoa(uint32(n)) }

func uitoa(n uint32) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
