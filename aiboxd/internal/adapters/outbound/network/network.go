// Package network implements sandboxports.Network with the netns + TAP setup
// proven by demo/jailer-net/run.sh, plus per-sandbox egress.
//
// The package is a FACADE over five layers, each of which imports strictly
// downward and never back up:
//
//	ports     the runner and firewall seams, and the error values (stdlib only)
//	naming    netns/TAP/MAC/veth names and the two /30s (stdlib only)
//	firewall  the iptables and nft implementations (ports)
//	egress    the host-side sequence and its teardown (ports, naming, sandbox)
//	reconcile the startup namespace-handle sweep (stdlib, naming)
//
// This file and its siblings below keep the public adapter surface — Attach,
// Detach, Carrier, Egress, ReconcileNetNS — and the aliases that let a caller
// name one slice without reaching into the layers.
//
// Attach creates the namespace and TAP in the order run.sh's netns/TAP step does and
// returns as soon as the link is administratively up. Egress wires the host
// side for one sandbox: the veth pair, the host route back to the guest /30,
// IPv4 forwarding inside the namespace and on the host, proxy ARP in the
// namespace, the FORWARD ACCEPT rules, and the POSTROUTING MASQUERADE rule.
// Every step after the first records an undo so a failure reverses what it
// made, and Detach tears the same objects down.
//
// Carrier is a POST-BOOT step, not part of Attach. A TAP has no carrier until
// a process holds its tun fd, which is the VMM at boot; Attach therefore never
// polls for LOWER_UP, and Carrier waits for LOWER_UP (bounded by
// CarrierTimeout) only after Runtime.Boot.
package network

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"time"

	"aiboxd/internal/adapters/outbound/network/egress"
	"aiboxd/internal/adapters/outbound/network/naming"
	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/adapters/outbound/network/reconcile"
	"aiboxd/internal/domain/sandbox/model"
	sandboxports "aiboxd/internal/domain/sandbox/ports"
)

// prefixLen is the one prefix length this topology proves; it is the naming
// slice's PrefixLen, aliased so the call sites here read as the argv they are.
const prefixLen = naming.PrefixLen

// TapNameMaxLen is IFNAMSIZ minus the NUL: a TAP name is 15 bytes at most.
// Longer names are silently truncated by the kernel in some paths and rejected
// in others (run.sh's TAP/IFNAMSIZ note).
const TapNameMaxLen = naming.TapNameMaxLen

// defaultNetNSDir is where `ip netns` keeps its handles and where the jailer's
// --netns argument points (run.sh's `--netns` argument).
const defaultNetNSDir = "/var/run/netns"

// Poll defaults. Carrier appears only once the VMM holds the tap fd, so the
// budget has to outlast a boot; it is bounded so a link that never carries is a
// named error rather than a hang.
const (
	defaultCarrierTimeout = 5 * time.Second
	defaultPollInterval   = 100 * time.Millisecond
)

var (
	// ErrInvalidConfig is returned by New for a configuration that could not
	// work, and wrapped by ValidatePrefix.
	ErrInvalidConfig = ports.ErrInvalidConfig
	// ErrNetNSCreate is the netns creation failure.
	ErrNetNSCreate = ports.ErrNetNSCreate
	// ErrCarrierTimeout is returned when the TAP never reports LOWER_UP.
	ErrCarrierTimeout = ports.ErrCarrierTimeout
	// ErrNoFirewallTool is returned by Egress when the host has neither
	// iptables nor nft.
	ErrNoFirewallTool = ports.ErrNoFirewallTool
	// ErrEgress is the wrapper for a failed egress step other than the missing
	// tool.
	ErrEgress = ports.ErrEgress
	// ErrSubnetCollision is returned by Egress when the /30 derived for this
	// sandbox is already routed on ANOTHER device. It wraps ErrEgress.
	ErrSubnetCollision = ports.ErrSubnetCollision
)

// FirewallTool is the NAT implementation seam. The two implementations are the
// only place iptables and nft differ.
type FirewallTool = ports.FirewallTool

// Runner executes one external command and returns its stdout. It is the
// package's only process seam.
type Runner = ports.Runner

// ExecRunner is the production Runner: exec.CommandContext, with stderr
// captured so a failure can name what the command said.
type ExecRunner = ports.ExecRunner

// CmdError is a failed command: the argv that ran, its exit code, its stderr
// and the underlying error.
type CmdError = ports.CmdError

// NetNSInspector is the namespace-identity seam used by ReconcileNetNS.
type NetNSInspector = reconcile.NetNSInspector

// Config is the adapter's configuration. It holds no package-level state.
type Config struct {
	// Runner executes every command. Required. Production passes ExecRunner{};
	// tests pass a recorder.
	Runner Runner
	// NetNSDir holds the namespace handles. `ip netns` resolves it itself, so
	// this adapter only needs it to derive the handle path and to report it;
	// the jailer is handed the same directory (run.sh's `--netns` argument,
	// firecracker.Config.NetNSDir).
	NetNSDir string
	// VMMUID and VMMGID are the uid/gid the VMM runs as — the same values the
	// jailer is given as --uid/--gid (run.sh's `--uid`/`--gid` and `RUN_UID`/`RUN_GID`). The TAP is created
	// owned by VMMUID because the kernel grants TUNSETIFF to an unprivileged
	// caller only when the device's owner uid matches its euid (run.sh's TAP-owner note).
	VMMUID uint32
	VMMGID uint32
	// CarrierTimeout bounds the LOWER_UP poll. Zero means 5s.
	CarrierTimeout time.Duration
	// PollInterval is the gap between link observations. Zero means 100ms.
	PollInterval time.Duration
	// LookPath finds a firewall executable. Zero means exec.LookPath; it is a
	// seam so a test can pin which tools a host has without installing any.
	LookPath func(name string) (string, error)
	// FirewallBackend is the `firewall-backend` setting: "iptables", "nft", or
	// "" / "auto" to probe the host. It is passed through to the egress slice,
	// which owns the selection.
	FirewallBackend string
	// Namespaces reads namespace identities for ReconcileNetNS. Zero means
	// reconcile.NewProcInspector(), which stats the real <NetNSDir> and /proc; a
	// test supplies a fake so the reconcile never depends on the host's namespaces.
	Namespaces NetNSInspector
}

// Network implements sandboxports.Network.
type Network struct {
	cfg Config
	// egress is the host-side wiring, built from the same runner and lookup
	// this adapter was configured with. It is a POINTER so every Egress and
	// Detach runs against one value rather than a copy per call.
	egress *egress.Egress
}

var _ sandboxports.Network = (*Network)(nil)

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
		cfg.Namespaces = reconcile.NewProcInspector()
	}
	return &Network{
		cfg: cfg,
		egress: &egress.Egress{
			Runner:          cfg.Runner,
			LookPath:        cfg.LookPath,
			FirewallBackend: cfg.FirewallBackend,
		},
	}, nil
}

// ValidatePrefix rejects anything but the proven /30.
func ValidatePrefix(p int) error {
	if p != prefixLen {
		return fmt.Errorf("%w: prefix length %d is not /%d: a /%d is the proven topology (host .1, guest .2)", ErrInvalidConfig, p, prefixLen, prefixLen)
	}
	return nil
}

// NetNSPath is where `ip netns` keeps the handle for name.
func (n *Network) NetNSPath(name string) string { return filepath.Join(n.cfg.NetNSDir, name) }

// run executes one argv through the runner, naming the command on failure.
func (n *Network) run(ctx context.Context, argv []string) ([]byte, error) {
	return ports.Run(n.cfg.Runner, ctx, argv)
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
func isAlreadyGone(err error) bool { return egress.IsAlreadyGone(err) }

// Egress implements sandboxports.Network's egress step by delegating to the egress
// slice, which owns the host-side sequence, the forwarding writes, the proxy
// ARP verification and the teardown.
func (n *Network) Egress(ctx context.Context, att model.Attachment) (model.Attachment, error) {
	return n.egress.Egress(ctx, att)
}

// ReconcileNetNS removes namespace handles that nothing holds.
func (n *Network) ReconcileNetNS(ctx context.Context, log func(string, ...any)) (removed, kept int, err error) {
	return reconcile.Reconcile(ctx, reconcile.Input{
		NetNSDir:   n.cfg.NetNSDir,
		Namespaces: n.cfg.Namespaces,
		NetNSPath:  n.NetNSPath,
		Run: func(ctx context.Context, argv []string) (string, error) {
			out, err := n.run(ctx, argv)
			return string(out), err
		},
		IsAlreadyGone: isAlreadyGone,
	}, log)
}
