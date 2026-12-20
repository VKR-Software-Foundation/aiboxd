package options

import (
	"errors"
	"fmt"
	"strings"

	"aiboxd/internal/composition/wiring"
	cmdp "aiboxd/internal/contexts/command"
	"aiboxd/internal/infra/artifacts"
	"aiboxd/internal/infra/network"
	"aiboxd/internal/infra/runtime/firecracker"
	"aiboxd/internal/shared/kernel"
	"aiboxd/internal/testkit/fake"
)

// This file builds the ADAPTER CONFIGS from the resolved options: the artifact
// store, Firecracker, the network and the kata agent.
//
// It is separate from backend.go because these functions are pure translations of
// flags into config structs, and a reader checking "does -dns reach the guest"
// should find a function per adapter rather than a wall of options handling.

// It is a named type rather than two loose uint32s so the two call sites cannot
// each pick up a different variable by accident.
type VMIDs struct {
	uid uint32
	gid uint32
}

// newVMIDs reads -vmm-uid/-vmm-gid ONCE into locals.
//
// THE REASON THIS FUNCTION EXISTS: firecracker.Config.RunUID/RunGID and
// network.Config.VMMUID/VMMGID must be the same values. If they drift, the TAP
// is created owned by one uid and the VMM runs as another; TUNSETIFF then fails
// with EPERM inside the VMM (run.sh:479-484), and the symptom is a guest that
// boots with no NIC. That presents as a guest or kernel bug and costs hours to
// place. One source, read once, passed twice, is what makes drift impossible
// to express rather than merely unlikely.
func (o *Options) NewVMIDs() VMIDs {
	return VMIDs{uid: uint32(o.vmmUID), gid: uint32(o.vmmGID)}
}

// firecrackerConfig returns the runtime adapter's configuration bound to the
// SAME VMIDs the network adapter is given.
//
// hostHard is this process's hard RLIMIT_NOFILE, and it is a PARAMETER so the
// derivation is testable without a host and so this function stays pure: the
// jailer's budget is min(hostHard, ceiling) when -vmm-no-file did not state one.
func (o *Options) FirecrackerConfig(ids VMIDs, hostHard uint64) firecracker.Config {
	return firecracker.Config{
		JailerPath: o.jailerPath.value,
		ExecPath:   o.execPath.value,
		ChrootBase: o.chrootBase,
		NetNSDir:   o.netNSDir,
		// RunUID/RunGID are `ids`, not o.vmmUID/o.vmmGID again: the whole point
		// of passing ids through is that there is one read of the flags.
		RunUID: ids.uid,
		RunGID: ids.gid,
		// The jailer's descriptor budget. It is SET here rather than left empty,
		// because an empty field means the adapter's own pinned default
		// (no-file=4096, run.sh:575) — a constant that takes no account of this
		// host. checkJailerNoFile has already refused a value above hostHard.
		ResourceLimit: fmt.Sprintf("no-file=%d",
			JailerNoFile(uint64(o.vmmNoFile), uint64(o.vmmNoFileCeiling), hostHard)),
	}
}

// networkConfig returns the network adapter's configuration bound to the SAME
// VMIDs the runtime adapter is given.
func (o *Options) NetworkConfig(ids VMIDs) network.Config {
	return network.Config{
		// The TAP is created owned by VMMUID because the kernel grants
		// TUNSETIFF to an unprivileged caller only when the device's owner uid
		// matches its euid (run.sh:475-484). This MUST be the jailer's --uid.
		VMMUID:   ids.uid,
		VMMGID:   ids.gid,
		NetNSDir: o.netNSDir,
		// ExecRunner is the production process seam; a test substitutes it.
		Runner: network.ExecRunner{},
	}
}

// artifactsConfig binds the artifact store to the parsed backend and the SAME
// gid policy the container spec is resolved under.
//
// KernelPath and GuestRootFSPath are threaded here because the store, not the
// runtime adapter, is what reports the host paths the runtime boots from
// (sandbox.Artifact). requireAsset checks those two flags at startup; wiring only
// ONE of them — or neither — is what made every create after a successful
// registry pull fail with "firecracker: invalid boot spec: no kernel path":
// the flags were required, validated and then dropped before reaching anything
// that boots. The kernel is the -kernel asset and the rootfs is the kata guest
// image (-rootfs); the OCI image is packed separately and becomes the
// per-sandbox writable disk.
//
// The policy is threaded here and not only into the kata adapter because the
// store creates the default working directory inside every artifact and gives
// it to the image's user (artifacts.ensureWorkingDir). Its resolution is
// image.ImageConfig.UserIDs with this policy, which is the very call the
// container spec makes; a store with a different policy would give a non-root
// container a directory it cannot write.
//
// resolvers are the SAME list main resolved once and passes to run as `dns`,
// which reaches GuestSpec.DNS and hence CreateSandboxRequest.dns. The store is
// their SECOND consumer: it writes them into each artifact's /etc/resolv.conf,
// which is the file the CONTAINER reads. The agent's own guest-side bind mount
// never reaches the container's mount namespace (artifacts/resolvconf.go), so
// without this hop the container's resolver is whatever the image shipped.
// Threading the same slice is what keeps one decision from becoming two.
func ArtifactsConfig(o *Options, policy kernel.UserGroupPolicy, resolvers []string) artifacts.Config {
	return artifacts.Config{
		Root:            o.cacheDir,
		KernelPath:      o.kernelPath.value,
		GuestRootFSPath: o.rootFSPath.value,
		UserGroupPolicy: policy,
		Resolvers:       resolvers,
	}
}

// fileSystem selects the cmdp.GuestAgent that the fs/write, fs/read and fs/mkdir
// routes issue their guest commands on, or nil when the backend has no guest.
//
// It mirrors stdinWriter exactly, and for the same reason: the in-memory fake has
// no guest, so a wired agent there would let fs/write write bytes, fs/read answer
// 200 with bytes that came from a scripted double and fs/mkdir report a directory
// that does not exist. All three routes then answer a TYPED 501
// (handlers_fs.go:85-87, handlers_fs_read_mkdir.go:69-71) rather than pretending.
//
// fs/write is on this list because a file write is one exec INSIDE the container.
// It used to have its own selection (fileWriter -> cmdp.FileWriter -> kata
// CopyFile), which copied into the GUEST's shared directory where no container
// can see it: the route reported success and the file was invisible at the
// requested path. There is no second selection to keep in step any more.
//
// The decision is by BACKEND, never by whether the agent happens to implement
// cmdp.GuestAgent — the fake's agent does, and it must still yield nil.
func FileSystem(backend string, agent cmdp.GuestAgent) cmdp.GuestAgent {
	if backend != backendReal {
		return nil
	}
	return agent
}

// selectStream picks the cmdp.ExecStreamer for the chosen backend, for the same
// reason the other four ports are selected in one switch.//
// THE DEFECT THIS EXISTS TO PREVENT: Deps.Stream used to be
// newScriptedStreamer(rec) unconditionally. That is a scripted double — it never
// looks at the command and answers "hello\n"/exit 0 then exit 7 — so under
// -backend=real a command in a real Firecracker VM would report the script and
// look like success. A false success is worse than a failure: it makes any "the
// real backend works" claim through this binary false while appearing to confirm
// it.
//
// realAgent may be nil only for the fake backend, where the scripted double is
// the correct answer and the real adapter is never constructed (constructing it
// needs no VM, but handing it over would imply the fake ran on one).
func SelectStream(backend string, rec *fake.Recorder, realAgent cmdp.ExecStreamer) cmdp.ExecStreamer {
	return wiring.SelectStream(backend, rec, realAgent)
}

// ErrRealBackendUnavailable is the sentinel for "this binary was asked for the
// real adapters and could not wire them".
var ErrRealBackendUnavailable = errors.New("real backend unavailable")

// summarize is the startup line for the chosen backend, so a log that merely
// says "listening" cannot hide which adapters are running.
//
// It says that auth is REQUIRED but never what the token is: the startup line
// goes to stderr and, under a service manager, into a log. authEnabledSummary
// is a constant for that reason (TestAuthDoesNotLogTheToken). auth is the one
// line authSummary produced, which names the token's SOURCE — a flag, the
// environment, or the file a generated token was persisted to — and never its
// value.
//
// dns is printed as the RESOLVED list, not the flag: it is the value every
// guest actually receives, and on the derived path no flag was passed at all.
// The addresses are deployment configuration, not secrets.
func (o *Options) Summarize(ids VMIDs, dns []string, auth string) string {
	if o.backend == backendFake {
		return "backend=fake (in-memory doubles; no root, no Firecracker, no network) " +
			auth + " dns=" + strings.Join(dns, ",")
	}
	parts := []string{
		"backend=real",
		"assets-dir=" + o.assetsRoot,
		"firecracker=" + o.execPath.value,
		"jailer=" + o.jailerPath.value,
		"kernel=" + o.kernelPath.value,
		"rootfs=" + o.rootFSPath.value,
		"chroot-base=" + o.chrootBase,
		"cache-dir=" + o.cacheDir,
		"netns-dir=" + o.netNSDir,
		fmt.Sprintf("vmm=%d:%d", ids.uid, ids.gid),
		"dns=" + strings.Join(dns, ","),
		auth,
	}
	return strings.Join(parts, " ")
}
