// Package resumespike is a tool slice:
// it is the standalone gate that proves a preserved writable disk survives resume.
// It may depend on domain slices, outbound adapter facades and composition wiring; the rule is enforced by internal/tools/resumespike/tests/imports_test.go.
// Package resumespike is the resume spike: a standalone gate that proves a
// stopped sandbox's preserved writable disk survives a fresh-VM resume.
//
// THE QUESTION. @vercel/sandbox 5.4.0 stop preserves the sandbox's writable
// rootfs and resume boots a FRESH Firecracker VM from a reflink of it. The guest
// kata-agent in a fresh VM has an empty process map — no sandbox, no containers,
// no vsock sessions — so a resume must re-run the Provision RPC sequence.
// Provision is non-idempotent only WITHIN one guest lifetime (sandbox.GuestAgent),
// so the open question is whether that sequence, run against a guest that still
// has the previous lifetime's FILES, keeps those files and does not wipe the
// container rootfs.
//
// WHAT IT DOES. It replays the boot order internal/domain/sandbox/usecase/create.go's provision performs
// twice against ONE writable disk:
//
//  1. materialise the image, mint the per-sandbox writable (ArtifactStore.Writable)
//  2. attach, boot, wait carrier, wire egress, WaitReady, Provision
//  3. write a marker in the container, read the boot id, read resolv.conf
//  4. FLUSH the guest filesystem (bounded `sync`), then Runtime.Stop +
//     Network.Detach, KEEPING the writable (no Discard). The flush is mandatory:
//     Stop SIGKILLs the VMM, so unflushed writes die in page cache (the first
//     real run lost its marker exactly this way)
//  5. attach, boot a SECOND fresh VM on the same disk, WaitReady, Provision
//     again, then assert the marker is byte-identical, the boot id changed, exec
//     works, the container rootfs is intact and the resolver is present
//  6. always stop, detach and discard, on every path
//
// The package is internal rather than living in cmd/resume-spike so the flow,
// its ordering and its assertions are testable from a test package that does not
// need root; cmd/resume-spike is a thin main that calls Run.
package resumespike

import (
	"context"
	"fmt"
	"io"

	"aiboxd/internal/adapters/outbound/artifacts"
	"aiboxd/internal/adapters/outbound/host"
	"aiboxd/internal/composition/wiring"
	"aiboxd/internal/shared/kernel"
)

const (
	BackendFake = kernel.BackendFake
	backendReal = kernel.BackendReal

	// DefaultTestID is the id the spike runs as. It is fixed rather than minted
	// so a leftover disk is findable at <cache-dir>/sandboxes/<id>/artifact.ext4.
	// The operator should override it on a host shared with the daemon.
	DefaultTestID = "resume-spike"

	// spikeMarkerPath is the marker, INSIDE the container. The container is
	// chrooted to its own rootfs, so this path cannot reach the host or the
	// guest, and its survival is exactly the claim.
	spikeMarkerPath = "/resume-spike-marker"

	// containerRootfsProbe is a DIRECTORY in the image's own rootfs. Listing it —
	// never reading it — proves the container mount survived the second
	// Provision: /etc is populated by every image and is the container's, not the
	// guest's. The first real run of this probe used `/bin/cat /etc`, which fails
	// with "Is a directory" on a healthy rootfs, so the check itself was the
	// defect and blamed the resume. `ls -1` on a directory always prints at least
	// "." and ".." in busybox, so non-empty output is a real signal.
	ContainerRootfsProbe = "/etc"

	// containerRootfsListScript lists the probe directory. It is `sh -c` with
	// `ls` rather than an `/bin/ls` path because busybox's applet resolves through
	// $PATH, and an image that symlinks ls into /usr/bin would break a hardcoded
	// path. -1 keeps one entry per line so the output is trivially non-empty and
	// the report line stays readable.
	ContainerRootfsListScript = "ls -1 " + ContainerRootfsProbe

	// passLine is the single success line: the checks in one stable shape so a
	// script can match it exactly. It is unchanged by the pre-stop flush: sync
	// is a PRECONDITION of "marker-persisted" (a lost marker after a failed
	// flush would be a false accusation), not a fourth claim. The flush is
	// still printed on its own `observed sync=` line, and a failed flush fails
	// the run.
	PassLine = "PASS marker-persisted boot-id-changed exec-ok"

	// maxSandboxIDLen keeps the derived netns/TAP names inside IFNAMSIZ
	// (network.fitName). A longer id is refused rather than silently truncated
	// into a different namespace name.
	maxSandboxIDLen = 32

	// testResolvConf is what the fake guest answers for /etc/resolv.conf.
	testResolvConf = "nameserver 192.0.2.53\n"

	// defaultVMMNoFileCeiling caps the jailer's descriptor budget. The daemon
	// derives it the same way; it is a ceiling rather than the raw hard limit so
	// a host with an enormous RLIMIT_NOFILE does not hand the jailer a budget it
	// cannot use.
	defaultVMMNoFileCeiling = 1048576
)

// Options is every flag Run reads.
type Options struct {
	backend string

	assetsDir   string
	jailer      string
	firecracker string
	kernel      string
	rootfs      string

	chrootBase string
	cacheDir   string
	netNSDir   string

	dns       []string
	gidPolicy string

	image  string
	memory int
	vcpus  int

	testID string

	// vmmUID/vmmGID are the jailer's uid/gid and the TAP owner's — ONE pair, as
	// the daemon binds it with -vmm-uid/-vmm-gid.
	vmmUID uint
	vmmGID uint
}

// Run is the process body. It returns the exit code so a test can call it
// in-process and read what an operator would see.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	o, err := Parse(args)
	if err != nil {
		fmt.Fprintf(stderr, "resume-spike: %v\n", err)
		return 2
	}
	if err := o.validate(); err != nil {
		fmt.Fprintf(stderr, "resume-spike: %v\n", err)
		return 2
	}

	var s State
	switch o.backend {
	case BackendFake:
		store, guest := NewFakeStore(), NewFakeGuest()
		err = s.RunProbe(ctx, &o, store, NewFakeMode(guest, store), stdout)
	case backendReal:
		err = runReal(ctx, &o, &s, stdout)
	}
	if err != nil {
		fmt.Fprintf(stderr, "FAIL: %v\n", err)
		if s.WritablePath != "" {
			fmt.Fprintf(stdout, "observed writable=%s\n", s.WritablePath)
		}
		return 1
	}
	s.Report(stdout)
	return 0
}

// runReal wires the real adapters and runs the probe.
//
// The host adapters come from wiring.RealAdapters — the SAME construction the
// daemon performs — rather than a second copy here: two copies is two places for
// one adapter to gain a field the other misses, and the failure is silent (a TAP
// owned by a uid the VMM does not run as boots a guest with no NIC, which reads
// as a kernel bug).
func runReal(ctx context.Context, o *Options, s *State, w io.Writer) error {
	policy, err := o.policy()
	if err != nil {
		return err
	}
	dns, err := o.resolvers()
	if err != nil {
		return err
	}
	hard, err := host.NoFileHardLimit()
	if err != nil {
		return fmt.Errorf("read RLIMIT_NOFILE: %w", err)
	}
	jailer, firecracker, kernelPath, rootfs := o.AssetPaths()
	adapters, err := wiring.RealAdapters(wiring.RealConfig{
		ArtifactsRoot:   o.cacheDir,
		KernelPath:      kernelPath,
		GuestRootFSPath: rootfs,
		UserGroupPolicy: policy,
		Resolvers:       dns,
		JailerPath:      jailer,
		ExecPath:        firecracker,
		ChrootBase:      o.chrootBase,
		NetNSDir:        o.netNSDir,
		RunUID:          uint32(o.vmmUID),
		RunGID:          uint32(o.vmmGID),
		NoFileLimit:     wiring.NoFileLimitString(min(hard, defaultVMMNoFileCeiling)),
	})
	if err != nil {
		return err
	}
	mode, err := newRealMode(o, adapters)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "observed backend=real assets-dir=%s test-id=%s\n", o.assetsDir, o.testID)
	return s.RunProbe(ctx, o, adapters.Store, mode, w)
}

// policy resolves -gid-policy.
func (o *Options) policy() (UserGroupPolicy, error) {
	p, err := ParseUserGroupPolicy(o.gidPolicy)
	if err != nil {
		return 0, fmt.Errorf("-gid-policy: %w", err)
	}
	return p, nil
}

// resolvers is the guest's DNS list. It is required for -backend=real: a guest
// with no resolver boots Ready and fails every name lookup, and deriving it from
// the host's resolv.conf would repeat the systemd-resolved-stub defect the daemon
// refuses.
func (o *Options) resolvers() ([]string, error) {
	if len(o.dns) == 0 {
		return nil, fmt.Errorf("%w: -dns is required for -backend=real", errUsage)
	}
	return o.dns, nil
}

// The concrete artifact store the real path hands to the probe, asserted so a
// change to either interface fails here rather than in the wiring.
var _ ArtifactStore = (*artifacts.Store)(nil)
