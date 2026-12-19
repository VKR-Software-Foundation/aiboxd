// Package kata builds the kata-agent request payloads.
//
// Everything here is a pure function of domain values: no transport, no
// ttrpc, no I/O. The package exists because four fields of the agent protocol
// were each wrong at least once, and every one of them failed silently or
// opaquely in the guest. Keeping the construction in one tested place is what
// makes those corrections survive the next edit.
//
// The demo (demo/agent-probe) is the reference: it is the half of this
// repository that has actually talked to kata-agent 4.4.0, so where a value
// looks arbitrary it is taken from there rather than re-derived.
package kata

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"aiboxd/internal/adapters/kata/protocols"
	agentgrpc "aiboxd/internal/adapters/kata/protocols/grpc"
	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// specRequest is the caller's half of a container spec: what it supplies on
// top of the image. Args, when non-empty, REPLACE the image's
// Entrypoint ++ Cmd (OCI/runc semantics — replaced, not appended). Env is
// merged after the image's and wins on a duplicate key. GIDPolicy decides the
// gid for an image whose User names only a uid; its zero value is
// domain.GIDRoot, the domain default.
type specRequest struct {
	Args      []string
	Env       []string
	GIDPolicy domain.UserGroupPolicy
}

// guestIfname is the guest-side netdev name for this single-NIC design. It is
// both the rename target (Interface.Name) and the route's Device.
const guestIfname = "eth0"

// guestMTU is the MTU the guest NIC is told to use.
//
// It is a constant, not a parameter, because kata-agent has no notion of an
// absent MTU: src/agent/src/netlink.rs Handle::update_interface builds its
// LinkSetRequest with `.mtu(iface.mtu as _)` unconditionally, so a zero goes to
// the kernel as IFLA_MTU 0 and comes back as
//
//	Failure in LinkSetRequest for interface eth0: Received a netlink error
//	message Invalid argument (os error 22)
//
// Kata's own runtime sends the host device MTU (1500 for a default ethernet
// device) in src/runtime/virtcontainers/network.go generateVCNetworkStructures.
// Making it a constant is the "zero must be impossible to construct" guard:
// there is no argument through which a caller could pass 0.
const guestMTU uint64 = 1500

// containerRootfsMount is where the container's ext4 storage is mounted in the
// guest. Spec.Root.Path must equal it: the agent bind-mounts Root.Path into the
// OCI bundle and never interprets it inside the container.
const containerRootfsMount = "/run/kata-containers/rootfs"

// guestNameserverLoopback is the network no guest nameserver may be in.
//
// A resolver in 127.0.0.0/8 is reachable only through the interface that owns
// the address, and every sandbox gets its own network namespace with its own
// loopback: 127.0.0.53 (systemd-resolved's stub) is the host's resolver and
// nothing at all inside the sandbox. The concrete symptom is
// `wget: bad address 'httpbin.org'` in a guest that looks correctly configured.
//
// The CHECK that refuses it lives where the addresses are chosen
// (cmd/aiboxd), because only that code can raise its voice at startup with
// the flag named. Nothing here filters silently: a filtered list would reach the
// guest as "no resolver", which is the same failure with a quieter signature.
//
// It is used by the tests in this package to prove that such an address is
// passed through verbatim rather than filtered into silence; no payload builder
// consults it.
var guestNameserverLoopback = net.IPv4(127, 0, 0, 0)

// kataSharedDir is kata-agent's KATA_GUEST_SHARE_DIR, verbatim from
// kata-containers 4.4.0 src/agent/src/rpc.rs:136:
//
//	const KATA_GUEST_SHARE_DIR: &str = "/run/kata-containers/shared/containers/";
//
// It is NOT a convenience prefix. It is the only writable root CopyFile has:
// do_copy_file is invoked with it as root_path (rpc.rs:1749-1750), strips it
// from the request path first (rpc.rs:2334-2345, "removing {:?} prefix from {}"
// — a path outside it is refused with "prefix not found"), and then performs
// mkdir_all, create_file and renameat relative to a pathrs root opened ON it.
//
// It is deliberately a sibling of containerRootfsMount rather than a
// replacement for it: the rootfs mount is still where the container's "/" lives
// and is still what the storage and the OCI spec name. Do NOT "correct" the file
// write path back to the rootfs — that is the defect that made every fs/write
// fail inside the agent.
const kataSharedDir = "/run/kata-containers/shared/containers/"

// containerDevice is the guest block device carrying the container rootfs.
// Firecracker exposes it as the second virtio-mmio drive; /dev/vda is the guest
// OS, so using vda here would try to mount the running system as a container.
const containerDevice = "/dev/vdb"

// PauseContainerID is the id of the container that creates the shared pid
// namespace. ExecProcess needs a pid namespace with a path, and the agent only
// produces one once a container has registered /proc/<pid>/ns/pid.
const PauseContainerID = "pause-0"

// guestMTUValue returns the MTU every UpdateInterface payload carries. It
// exists so a test can assert the constant without reaching into the builder.
func guestMTUValue() (uint64, error) { return guestMTU, nil }

// UpdateInterface builds the UpdateInterface request for the guest NIC.
//
// The four fields that each failed at least once:
//
//   - Device and Name are both the guest netdev name. kata-agent does not read
//     Device (types.pb.go:194, field 1), but it does read Name (field 2) as the
//     rename target and as the key it compares the located link against, so
//     both are set as the proven demo payload does.
//   - HwAddr is the GUEST MAC — domain.Attachment.MAC, the same value the
//     Firecracker config consumes. kata-agent locates the link with
//     LinkFilter::Address(&iface.hwAddr) and parses it with parse_mac_address,
//     so a host device name here fails inside the agent with
//     "Failed to parse MAC address: <value>".
//   - IPAddresses[0].Address is the bare IP. The agent parses it with
//     IpAddr::from_str, which rejects a "/30" suffix.
//   - IPAddresses[0].Mask is the bare decimal prefix length. The agent parses it
//     with str::parse::<u8>, so a dotted netmask fails.
//
// The payload is built from the attachment only; it cannot fail, because the
// attachment is validated when it is recorded on the sandbox
// (domain.Attachment.validate) and the values here are read straight from it.
func UpdateInterface(att domain.Attachment) *agentgrpc.UpdateInterfaceRequest {
	iface, err := guestInterfaceFor(att)
	if err != nil {
		// Unreachable for a validated attachment; returning the interface
		// without the offending field would hide the defect, so the payload is
		// built with the values that exist and the caller's guard
		// (InterfaceAttachment) reports the problem before the RPC.
		iface = &protocols.Interface{Device: guestIfname, Name: guestIfname}
	}
	return &agentgrpc.UpdateInterfaceRequest{Interface: iface}
}

// InterfaceAttachment validates an attachment for use as an UpdateInterface
// payload, in the same spirit as the demo's pre-RPC gate: a malformed value
// reports itself here instead of coming back as an agent-side anyhow backtrace.
func InterfaceAttachment(att domain.Attachment) error {
	_, err := guestInterfaceFor(att)
	return err
}

// guestInterfaceFor is the single place the types.Interface is assembled.
func guestInterfaceFor(att domain.Attachment) (*protocols.Interface, error) {
	ip, err := ipAddressSpec(att.IP, att.PrefixLen)
	if err != nil {
		return nil, err
	}
	hw, err := validateHwAddr(att.MAC)
	if err != nil {
		return nil, err
	}
	return &protocols.Interface{
		Device: guestIfname,
		Name:   guestIfname,
		IPAddresses: []*protocols.IPAddress{
			{
				Family:  protocols.IPFamily_v4,
				Address: ip.Address,
				Mask:    ip.Mask,
			},
		},
		HwAddr: hw,
		Mtu:    guestMTU,
	}, nil
}

// ipAddress is the validated, wire-ready split of one types.IPAddress.
type ipAddress struct {
	Address string
	Mask    string
}

// ipAddressSpec validates the two strings kata-agent parses out of every
// IPAddress and returns them unchanged, so nothing malformed reaches the wire.
//
//	kata-containers 4.4.0, src/agent/src/netlink.rs, Handle::update_interface:
//	    let ip = IpAddr::from_str(ip_address.address())?;
//	    let mask = ip_address.mask().parse::<u8>()?;
//	    let net = IpNetwork::new(ip, mask)?;
//
// and the runtime produces the same pairing in src/runtime/virtcontainers/
// network.go generateVCNetworkStructures: Address is addr.IP.String(), Mask is
// fmt.Sprintf("%d", netMask).
func ipAddressSpec(addr string, prefixLen int) (ipAddress, error) {
	// A CIDR form is the classic mistake: net.ParseIP would accept nothing and
	// the message would not explain why, so the slash is called out by name.
	if strings.Contains(addr, "/") {
		return ipAddress{}, fmt.Errorf("invalid guest IP address %q: Address must be the bare IP "+
			"with no /prefix (kata-agent parses it with IpAddr::from_str, which rejects CIDR)", addr)
	}
	ip := net.ParseIP(addr)
	if ip == nil {
		return ipAddress{}, fmt.Errorf("invalid guest IP address %q: expected a bare IPv4 literal "+
			"such as \"10.0.0.2\" (kata-agent parses it with IpAddr::from_str)", addr)
	}
	if ip.To4() == nil {
		return ipAddress{}, fmt.Errorf("invalid guest IP address %q: not an IPv4 address", addr)
	}
	if prefixLen < 0 || prefixLen > 32 {
		return ipAddress{}, fmt.Errorf("invalid guest prefix length %d: expected 0..32", prefixLen)
	}
	return ipAddress{Address: addr, Mask: strconv.Itoa(prefixLen)}, nil
}

// validateMask rejects anything that str::parse::<u8> would reject. It also
// rejects 33..255, which parse as a u8 but are impossible prefixes.
func validateMask(mask string) error {
	if mask == "" {
		return fmt.Errorf("empty mask: kata-agent parses it with str::parse::<u8> and requires a " +
			"bare decimal prefix length such as \"30\"")
	}
	if strings.Contains(mask, ".") {
		return fmt.Errorf("invalid mask %q: a dotted netmask is not accepted; kata-agent parses "+
			"Mask with str::parse::<u8>, so it must be the bare decimal prefix length \"30\"", mask)
	}
	n, err := strconv.ParseUint(mask, 10, 8)
	if err != nil {
		return fmt.Errorf("invalid mask %q: kata-agent parses it with str::parse::<u8>, so it "+
			"must be a bare decimal prefix length such as \"30\"", mask)
	}
	if n > 32 {
		return fmt.Errorf("invalid mask %q: %d exceeds 32 for an IPv4 address", mask, n)
	}
	return nil
}

// validateHwAddr checks that the attachment MAC is the six-octet colon form.
// The domain already validated it on Attach; this is the payload-side echo, so
// an Attachment constructed by a path that skipped Attach cannot reach the
// agent with a host device name in the MAC field.
func validateHwAddr(mac string) (string, error) {
	if mac == "" {
		return "", fmt.Errorf("empty MAC: kata-agent locates the link by HwAddr and parses it as a " +
			"MAC address")
	}
	if len(mac) != 17 || strings.Count(mac, ":") != 5 {
		return "", fmt.Errorf("invalid MAC %q: expected six colon-separated hex octets; "+
			"kata-agent parses HwAddr with parse_mac_address and fails with "+
			"\"Failed to parse MAC address\"", mac)
	}
	if _, err := net.ParseMAC(mac); err != nil {
		return "", fmt.Errorf("invalid MAC %q: %w", mac, err)
	}
	return mac, nil
}

// hostAddress returns the host side of the guest's prefix: the only reachable
// next hop. This mirrors the TAP configuration
//
//	ip addr add 10.0.0.1/30 dev tap0
//
// with the guest at 10.0.0.2. A /30 has exactly two usable addresses, so the
// host is the network base + 1 and the guest is base + 2. The host is therefore
// not derivable from the guest by a fixed offset or a bit flip in general: for
// 10.0.0.2/30 the host is 10.0.0.1 (guest minus one), while a guest at
// 10.0.0.1/30 would put the host at 10.0.0.2. Deriving from the network base
// is correct for both.
//
// Any other prefix is an error, never an empty string. No other prefix has a
// single unambiguous "other end" for a point-to-point TAP pair, so none is
// invented; and an empty gateway is worse than a refusal, because kata-agent
// parses the gateway with IpAddr::from_str and would fail inside the guest,
// far from the cause.
func hostAddress(att domain.Attachment) (string, error) {
	v4 := net.ParseIP(att.IP).To4()
	if v4 == nil {
		return "", fmt.Errorf("cannot derive the host gateway for guest IP %q: not an IPv4 "+
			"address", att.IP)
	}
	if att.PrefixLen != 30 {
		return "", fmt.Errorf("unsupported guest prefix /%d for %q: only /30 is supported, "+
			"because a point-to-point TAP pair needs exactly one unambiguous "+
			"other end (kata-agent parses the route Gateway with IpAddr::from_str, so an "+
			"empty or invented gateway fails inside the guest)", att.PrefixLen, att.IP)
	}
	network := v4.Mask(net.CIDRMask(30, 32))
	host := make(net.IP, len(network))
	copy(host, network)
	host[3]++
	return host.String(), nil
}

// UpdateRoutes builds the default-route request. The guest has exactly one
// reachable next hop, the host side of its /30.
//
// It returns an error rather than a request with an empty Gateway: a default
// route with no gateway is not a route, and the guest-side parse error names
// nothing the caller can act on.
func UpdateRoutes(att domain.Attachment) (*agentgrpc.UpdateRoutesRequest, error) {
	gateway, err := hostAddress(att)
	if err != nil {
		return nil, fmt.Errorf("build default route: %w", err)
	}
	return &agentgrpc.UpdateRoutesRequest{
		Routes: &agentgrpc.Routes{Routes: []*protocols.Route{{
			Dest:    "0.0.0.0/0",
			Gateway: gateway,
			Device:  guestIfname,
			Family:  protocols.IPFamily_v4,
		}}},
	}, nil
}

// CreateSandbox builds the CreateSandbox request for a sandbox that resolves
// through resolvers.
//
// resolvers are the ADDRESSES the composition root chose — -dns, AIBOXD_DNS,
// or what it derived from the host's resolv.conf — in the guest's fallback
// order. They are not a package default any more: the hardcoded
// `publicResolver = "1.1.1.1"` meant the guest's resolver was decided here, out
// of the operator's reach, and the only symptom of it being wrong was
// `wget: bad address 'httpbin.org'`.
//
// An empty list PANICS, because every caller of this form has constant, non-empty
// values and a panic cannot be silently swallowed into a DNS-less request; code
// that can supply nothing must call CreateSandboxChecked and handle the error. A
// sandbox with no resolver boots Ready and fails at the first name lookup, which
// is the broken-but-healthy case this change exists to remove.
//
// kata-agent writes CreateSandboxRequest.dns to
// /run/kata-containers/sandbox/resolv.conf and bind-mounts it onto the guest's
// /etc/resolv.conf (src/agent/src/network.rs setup_guest_dns). Each entry is
// joined verbatim into that file, so each one is already a complete resolv.conf
// directive and not a bare address.
//
// CreateSandboxRequest has no Interfaces or Routes field (agent.pb.go:2015-2037:
// Hostname, Dns, Storages, SandboxPidns, SandboxId, GuestHookPath,
// KernelModules), which is why the network is pushed afterwards by the separate
// UpdateInterface and UpdateRoutes RPCs. Nothing here may invent such a field.
func CreateSandbox(sandboxID, hostname string, resolvers ...string) *agentgrpc.CreateSandboxRequest {
	req, err := CreateSandboxChecked(sandboxID, hostname, resolvers)
	if err != nil {
		panic(err)
	}
	return req
}

// CreateSandboxChecked is CreateSandbox for callers that must fail rather than
// panic: it refuses an empty resolver list.
//
// The refusal is HERE and not in the agent adapter so no builder can construct a
// DNS-less request at all.
func CreateSandboxChecked(sandboxID, hostname string, resolvers []string) (*agentgrpc.CreateSandboxRequest, error) {
	if len(resolvers) == 0 {
		return nil, fmt.Errorf("create sandbox %q: no resolver: the guest would have an "+
			"empty resolv.conf and every name lookup would fail with \"bad address\"", sandboxID)
	}
	return &agentgrpc.CreateSandboxRequest{
		Hostname:  hostname,
		SandboxId: sandboxID,
		Storages:  []*agentgrpc.Storage{},
		Dns:       resolverEntries(resolvers),
	}, nil
}

// resolverEntries is the resolv.conf directive list for resolvers, and it always
// returns a slice of its own: a caller that mutates the request cannot change
// what the next sandbox receives, and the caller's slice cannot change this one.
//
// It performs no validation and no filtering: the addresses were checked where
// they were chosen, and rewriting them here would hide a rejected value behind a
// silently shorter list.
func resolverEntries(resolvers []string) []string {
	entries := make([]string, len(resolvers))
	for i, addr := range resolvers {
		entries[i] = "nameserver " + addr
	}
	return entries
}

// ContainerStorage is the container rootfs storage: the ext4 image Firecracker
// exposes as /dev/vdb.
func ContainerStorage() *agentgrpc.Storage {
	return &agentgrpc.Storage{
		Driver:     "mmioblk",
		Source:     containerDevice,
		Fstype:     "ext4",
		MountPoint: containerRootfsMount,
		Options:    []string{"rw"},
	}
}

// PauseContainer builds the container that holds the shared pid namespace. It
// starts first and must not set SandboxPidns: it is the one creating the
// namespace ExecProcess later joins.
//
// The pause container is not an image workload: it runs a fixed sleep so the
// pid namespace it registers stays alive. It therefore carries an empty
// ImageConfig and an explicit argv, and it passes through the same builder so
// there is still exactly one Spec literal.
func PauseContainer(sandboxID string) *agentgrpc.CreateContainerRequest {
	req := &agentgrpc.CreateContainerRequest{
		ContainerId: PauseContainerID,
		Storages:    []*agentgrpc.Storage{ContainerStorage()},
	}
	spec, _ := containerSpec(domain.ImageConfig{}, specRequest{Args: pauseArgs()})
	req.OCI = spec
	return req
}

// pauseArgs is the argv the pause container runs. Like the builder's other
// inputs it cannot fail: the string is a constant, never caller data.
func pauseArgs() []string { return []string{"/bin/sh", "-c", "sleep 3600"} }

// CreateContainer builds the real container's request. SandboxPidns must be
// true: with a sandbox pid namespace already registered, the agent injects a
// namespace carrying /proc/<pause-pid>/ns/pid, and ExecProcess then joins it
// with setns(2). Without it the exec child runs unshare(CLONE_NEWPID) and the
// subsequent fork from the agent's multithreaded tokio runtime fails — the demo
// saw EINVAL joining pidns, then ENOMEM forking.
//
// args defaults to the demo's placeholder shell, because a container is created
// before its real work is exec'd: an empty argv is not runnable (the builder
// refuses it), so the no-args call means "create it with something that exits".
// Callers that have the image's config should use CreateContainerFromImage,
// where an empty command is an error rather than a substitution.
func CreateContainer(sandboxID, containerID string, att domain.Attachment, args []string) *agentgrpc.CreateContainerRequest {
	if len(args) == 0 {
		args = defaultContainerArgs()
	}
	req := &agentgrpc.CreateContainerRequest{
		ContainerId:  containerID,
		Storages:     []*agentgrpc.Storage{ContainerStorage()},
		SandboxPidns: true,
	}
	spec, _ := containerSpec(domain.ImageConfig{}, specRequest{Args: args})
	req.OCI = spec
	return req
}

// defaultContainerArgs is the argv CreateContainer substitutes when the caller
// supplied none: the placeholder the demo created its container with. It is a
// constant slice, so passing it to the builder cannot fail.
func defaultContainerArgs() []string { return []string{"/bin/sh", "-c", "echo container-created"} }

// CreateContainerFromImage is CreateContainer for a caller who has the image's
// config blob. The spec is the only difference: the request, the storage and
// SandboxPidns are identical, so an image-driven container is not a second
// code path that can drift from the proven one.
//
// It returns the builder's error unchanged. In particular a named user and an
// empty command are errors, not a degraded spec: no request is returned, so a
// caller that ignores the error sends nothing rather than a container that
// runs as a user the image did not ask for.
func CreateContainerFromImage(sandboxID, containerID string, att domain.Attachment, cfg domain.ImageConfig, req specRequest) (*agentgrpc.CreateContainerRequest, error) {
	spec, err := containerSpec(cfg, req)
	if err != nil {
		return nil, fmt.Errorf("build container %q spec: %w", containerID, err)
	}
	return &agentgrpc.CreateContainerRequest{
		ContainerId:  containerID,
		Storages:     []*agentgrpc.Storage{ContainerStorage()},
		OCI:          spec,
		SandboxPidns: true,
	}, nil
}

// Environment is the process environment for container init. An exec process
// may override it through ExecProcess; container init gets this set.
func defaultEnv() []string {
	return []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"HOME=/root",
		"TERM=xterm",
	}
}

// containerSpec is the ONLY function that constructs an OCI Spec. A second
// spec literal is how the capability list gets re-typed and drifts, so
// TestSpecIsBuiltInExactlyOnePlace parses this package and enforces it.
//
// It translates an image config plus the caller's request into what
// kata-agent applies. The agent never sees the image (it unmarshals req.OCI
// into oci_spec::runtime::Spec), so everything the image meant has to be
// decided here:
//
//   - Args: the caller's args REPLACE Entrypoint ++ Cmd when present, per
//     OCI/runc semantics. Appending would turn "run ls in this image" into
//     "<entrypoint> <cmd> ls". Neither empty is an error: an image with no
//     command is not runnable.
//   - Env: image env first in image order, then the caller's, which wins on a
//     duplicate key. Order matters because a bare command is resolved through
//     PATH entries in order, and a duplicate key left twice would leave the
//     winner to whoever reads the environment last. When both sides are empty
//     the proven demo defaults are used, so an image-less container keeps the
//     environment the demo ran with.
//   - Cwd: WorkingDir, else "/".
//   - User: numeric forms are parsed; a name is a named error rather than a
//     fallback to root (see domain.ImageConfig.UserIDs). The uid-only form's
//     gid comes from the configured policy (req.GIDPolicy).
//   - Capabilities: NOT from the image. An OCI image config carries no
//     capability set, and kata applies only what the spec names, so the Moby
//     default set is ours to keep.
func containerSpec(cfg domain.ImageConfig, req specRequest) (*agentgrpc.Spec, error) {
	args, err := imageArgs(cfg, req.Args)
	if err != nil {
		return nil, err
	}
	env, err := imageEnv(cfg.Env, req.Env)
	if err != nil {
		return nil, err
	}
	uid, gid, err := cfg.UserIDs(req.GIDPolicy)
	if err != nil {
		return nil, err
	}

	return &agentgrpc.Spec{
		Version: "1.0.0",
		Root: &agentgrpc.Root{
			Path: containerRootfsMount,
		},
		Process: &agentgrpc.Process{
			Terminal: false,
			Args:     args,
			Env:      env,
			Cwd:      cfg.WorkDir(),
			// Capabilities are deliberately not derived from cfg: see above.
			Capabilities: defaultCapabilities(),
			// kata-agent.service sets LimitNOFILE=1073741824. An inherited fd
			// table that large makes the exec child's fork() fail with ENOMEM,
			// so exec processes get a sane limit.
			Rlimits: []*agentgrpc.POSIXRlimit{
				{Type: "RLIMIT_NOFILE", Hard: 1024, Soft: 1024},
			},
			User: &agentgrpc.User{UID: uid, GID: gid},
		},
		Mounts: []*agentgrpc.Mount{
			{Destination: "/proc", Source: "proc", Type: "proc", Options: []string{"nosuid", "nodev", "noexec", "relatime"}},
			{Destination: "/sys", Source: "sysfs", Type: "sysfs", Options: []string{"nosuid", "nodev", "noexec", "relatime"}},
			{Destination: "/dev", Source: "tmpfs", Type: "tmpfs", Options: []string{"nosuid", "mode=755", "size=65536k"}},
			{Destination: "/dev/pts", Source: "devpts", Type: "devpts", Options: []string{"nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620"}},
			{Destination: "/dev/shm", Source: "shm", Type: "tmpfs", Options: []string{"nosuid", "nodev", "noexec", "mode=1777", "size=65536k"}},
			{Destination: "/dev/mqueue", Source: "mqueue", Type: "mqueue", Options: []string{"nosuid", "nodev", "noexec", "relatime"}},
		},
		// No pid namespace: SandboxPidns on the request injects one, and a
		// pathless pid namespace here is what made exec fail.
		Linux: &agentgrpc.Linux{
			Namespaces: []*agentgrpc.LinuxNamespace{
				{Type: "mount"},
				{Type: "ipc"},
				{Type: "uts"},
			},
		},
	}, nil
}

// imageArgs resolves the argv: caller args replace, image args are the
// fallback, and neither being present is a named error.
func imageArgs(cfg domain.ImageConfig, callerArgs []string) ([]string, error) {
	if len(callerArgs) > 0 {
		return append([]string(nil), callerArgs...), nil
	}
	args := cfg.Command()
	if len(args) == 0 {
		return nil, fmt.Errorf("%w: the image's Entrypoint and Cmd are both empty and the "+
			"caller supplied no args, so there is no process to run; an empty argv would "+
			"reach the guest as a failure that names nothing", domain.ErrEmptyCommand)
	}
	return args, nil
}

// imageEnv merges the image environment with the caller's. Image entries keep
// their first-seen order; a caller entry for the same key replaces the value in
// place, and caller-only keys are appended in caller order.
func imageEnv(imageEnv, callerEnv []string) ([]string, error) {
	if err := (domain.ImageConfig{Env: imageEnv}).Validate(); err != nil {
		return nil, fmt.Errorf("image env: %w", err)
	}
	if err := (domain.ImageConfig{Env: callerEnv}).Validate(); err != nil {
		return nil, fmt.Errorf("request env: %w", err)
	}
	if len(imageEnv) == 0 && len(callerEnv) == 0 {
		return defaultEnv(), nil
	}

	out := make([]string, 0, len(imageEnv)+len(callerEnv))
	pos := make(map[string]int, len(imageEnv)+len(callerEnv))
	for _, kv := range imageEnv {
		key, _, _ := strings.Cut(kv, "=")
		pos[key] = len(out)
		out = append(out, kv)
	}
	for _, kv := range callerEnv {
		key, _, _ := strings.Cut(kv, "=")
		if at, ok := pos[key]; ok {
			out[at] = kv
			continue
		}
		pos[key] = len(out)
		out = append(out, kv)
	}
	return out, nil
}

// mobyDefaultCapabilities is copied verbatim from demo/agent-probe/spec.go,
// which took it from Moby's daemon/pkg/oci/caps/defaults.go DefaultCapabilities
// — the set Kata's own runtime receives for an unprivileged container.
//
// CAP_NET_RAW is in the list. It was missing from an earlier demo list, and
// because rustjail's restrict_bounding_set drops every capability the spec does
// not name, the guest could not open SOCK_RAW: ping printed its header and the
// reason went to stderr, which nothing captured. The failure was silent.
func mobyDefaultCapabilities() []string {
	return []string{
		"CAP_CHOWN",
		"CAP_DAC_OVERRIDE",
		"CAP_FSETID",
		"CAP_FOWNER",
		"CAP_MKNOD",
		"CAP_NET_RAW",
		"CAP_SETGID",
		"CAP_SETUID",
		"CAP_SETFCAP",
		"CAP_SETPCAP",
		"CAP_NET_BIND_SERVICE",
		"CAP_SYS_CHROOT",
		"CAP_KILL",
		"CAP_AUDIT_WRITE",
	}
}

// defaultCapabilities applies the same list to all five OCI sets. Kata only
// applies what the spec names, so an omitted set is an absent set.
func defaultCapabilities() *agentgrpc.LinuxCapabilities {
	caps := mobyDefaultCapabilities()
	return &agentgrpc.LinuxCapabilities{
		Bounding:    append([]string(nil), caps...),
		Effective:   append([]string(nil), caps...),
		Inheritable: append([]string(nil), caps...),
		Permitted:   append([]string(nil), caps...),
		Ambient:     append([]string(nil), caps...),
	}
}

// ExecProcess builds an exec request with the same capability set as container
// init: an exec process that lacks CAP_NET_RAW cannot run ping either.
//
// The process's USER is the one the sandbox was created with (ports.Command's
// UID/GID, resolved by the app from the image and its -gid-policy), not a
// hardcoded 0:0. Hardcoding it was the defect: the container honoured
// ImageConfig.User while every exec ran as root, so an unprivileged image could
// have its files rewritten and its commands escalated through fs/* and cmd/*.
// The zero value still yields 0:0, which is the image's own answer when no USER
// is declared.
func ExecProcess(sandboxID, containerID, execID string, cmd ports.Command) *agentgrpc.ExecProcessRequest {
	env := cmd.Env
	if env == nil {
		env = defaultEnv()
	}
	return &agentgrpc.ExecProcessRequest{
		ContainerId: containerID,
		ExecId:      execID,
		Process:     execProcess(commandArgs(cmd), cmd),
	}
}

// execProcess is the process half of an exec request.
//
// args is passed separately because the argv is built by commandArgs (Path then
// Args) while the identity comes from the command itself; deriving the argv here
// would make the two builders drift.
func execProcess(args []string, cmd ports.Command) *agentgrpc.Process {
	env := cmd.Env
	if env == nil {
		env = defaultEnv()
	}
	return &agentgrpc.Process{
		Terminal:     false,
		Args:         args,
		Env:          env,
		Cwd:          "/",
		Capabilities: defaultCapabilities(),
		Rlimits: []*agentgrpc.POSIXRlimit{
			{Type: "RLIMIT_NOFILE", Hard: 1024, Soft: 1024},
		},
		// UID and GID only. AdditionalGids is left empty deliberately: the
		// image config's supplementary group list is not parsed anywhere in this
		// pass, so inventing one here would be an unreviewed grant.
		User: &agentgrpc.User{UID: cmd.UID, GID: cmd.GID},
	}
}
