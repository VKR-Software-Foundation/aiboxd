package main

import (
	"context"
	"errors"
	"fmt"
	"io"

	"aiboxd/internal/adapters/artifacts"
	"aiboxd/internal/adapters/firecracker"
	"aiboxd/internal/adapters/kata"
	"aiboxd/internal/adapters/network"
	"aiboxd/internal/domain"
	"aiboxd/internal/host"
	"aiboxd/internal/ports"
)

// This file is the real backend: the same adapters and configuration the daemon
// builds in cmd/aiboxd's openBackend.
//
// The adapters are constructed with the daemon's own Config fields and ONE
// uid/gid pair, because the jailer's --uid/--gid and the TAP owner's must be the
// same value: a TAP created for a uid the VMM does not run as makes TUNSETIFF
// fail with EPERM inside the VMM, and the guest boots with no NIC.
//
// What the spike cannot share is the daemon's TOML loader: package main of
// cmd/aiboxd is not importable, so -config is accepted and not read, and every
// value it would carry is a flag here. The one host fact the daemon derives and
// the spike deliberately does not is -dns: it is required, because deriving it
// from resolv.conf would silently repeat the systemd-resolved-stub defect the
// daemon refuses.

const defaultVMMNoFileCeiling = 1048576

// realMode is bootMode over the real adapters.
type realMode struct {
	rt    *firecracker.Runtime
	net   *network.Network
	agent *kata.Agent
	// store is the SAME store runProbe minted the writable from. Materialize is
	// a cache hit on the second call, and it is the only port that returns
	// ImageConfig, which the container spec needs.
	store  ports.ArtifactStore
	image  domain.ImageRef
	memory domain.MemoryMiB
	vcpus  domain.VCPUs
	// writable is the per-sandbox disk, minted ONCE by runProbe and reused by
	// both boots. It is set by bindWritable before start.
	writable string
}

// runReal wires the real adapters and runs the probe.
func runReal(ctx context.Context, o *spikeOptions, s *spikeState, w io.Writer) error {
	mode, store, err := newRealMode(o)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "observed backend=real assets-dir=%s test-id=%s\n", o.assetsDir, o.testID)
	return s.runProbe(ctx, o, store, mode, w)
}

// newRealMode builds the adapters and resolves the values BootSpec needs once.
func newRealMode(o *spikeOptions) (*realMode, *artifacts.Store, error) {
	policy, err := domain.ParseUserGroupPolicy(o.gidPolicy)
	if err != nil {
		return nil, nil, fmt.Errorf("-gid-policy: %w", err)
	}
	if len(o.dns) == 0 {
		return nil, nil, errors.New("-dns is required for -backend=real: a guest with no resolver " +
			"boots Ready and fails every name lookup; pass the value the daemon uses")
	}
	image, err := domain.ParseImageRef(o.image)
	if err != nil {
		return nil, nil, fmt.Errorf("-image: %w", err)
	}
	mem, err := domain.NewMemoryMiB(orDefault(o.memory, domain.MinMemoryMiB))
	if err != nil {
		return nil, nil, fmt.Errorf("-memory: %w", err)
	}
	vcpus, err := domain.NewVCPUs(orDefault(o.vcpus, 1))
	if err != nil {
		return nil, nil, fmt.Errorf("-vcpus: %w", err)
	}

	store, err := artifacts.New(artifacts.Config{
		Root:            o.cacheDir,
		KernelPath:      o.kernel,
		GuestRootFSPath: o.rootfs,
		UserGroupPolicy: policy,
		Resolvers:       o.dns,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("construct the artifact store: %w", err)
	}

	hard, err := host.NoFileHardLimit()
	if err != nil {
		return nil, nil, fmt.Errorf("read RLIMIT_NOFILE: %w", err)
	}
	rt, err := firecracker.New(firecracker.Config{
		JailerPath:    o.jailer,
		ExecPath:      o.firecracker,
		ChrootBase:    o.chrootBase,
		NetNSDir:      o.netNSDir,
		RunUID:        uint32(o.vmmUID),
		RunGID:        uint32(o.vmmGID),
		ResourceLimit: fmt.Sprintf("no-file=%d", min(hard, defaultVMMNoFileCeiling)),
	})
	if err != nil {
		return nil, nil, fmt.Errorf("construct the firecracker runtime: %w", err)
	}

	net, err := network.New(network.Config{
		VMMUID:   uint32(o.vmmUID),
		VMMGID:   uint32(o.vmmGID),
		NetNSDir: o.netNSDir,
		Runner:   network.ExecRunner{},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("construct the network adapter: %w", err)
	}

	return &realMode{
		rt:     rt,
		net:    net,
		agent:  kata.NewAgent(0),
		store:  store,
		image:  image,
		memory: mem,
		vcpus:  vcpus,
	}, store, nil
}

// setWritable records the disk both boot cycles must boot from. A path that
// changed between them would make the "kept the disk" claim vacuous.
func (r *realMode) setWritable(path string) { r.writable = path }

func (r *realMode) attach(ctx context.Context, id string) (domain.Attachment, error) {
	return r.net.Attach(ctx, id)
}

func (r *realMode) detach(ctx context.Context, att domain.Attachment) error {
	return r.net.Detach(ctx, att)
}

// start is app/create.go's provision order, step for step: Boot, Carrier,
// Egress, WaitReady, Provision.
//
// It returns the attachment Egress produced (it adds HostPeer and HostPeerIP),
// which the caller must keep for Detach: an attachment without the peer leaks
// the veth and the NAT rule for the life of the host.
func (r *realMode) start(ctx context.Context, id string, att domain.Attachment, dns []string,
	policy domain.UserGroupPolicy) (ports.Machine, domain.Attachment, error) {
	art, err := r.store.Materialize(ctx, r.image)
	if err != nil {
		return nil, att, fmt.Errorf("re-read the artifact: %w", err)
	}
	if r.writable == "" {
		return nil, att, errors.New("the writable path is unset: runProbe must mint it before start")
	}

	m, err := r.rt.Boot(ctx, ports.BootSpec{
		SandboxID:       id,
		VCPUs:           r.vcpus,
		MemoryMiB:       r.memory,
		KernelPath:      art.KernelPath,
		RootFSPath:      art.RootFSPath,
		WritablePath:    r.writable,
		Network:         att,
		ConsoleLogPaths: []string{"fc-stderr.log", "serial.log"},
	})
	if err != nil {
		return nil, att, fmt.Errorf("boot %q: %w", id, err)
	}
	if err := r.net.Carrier(ctx, att); err != nil {
		_ = r.rt.Stop(context.WithoutCancel(ctx), m)
		return nil, att, fmt.Errorf("wait for carrier for %q: %w%s", id, err, r.diagnose(m))
	}
	eg, err := r.net.Egress(ctx, att)
	if err != nil {
		_ = r.rt.Stop(context.WithoutCancel(ctx), m)
		return nil, att, fmt.Errorf("wire egress for %q: %w", id, err)
	}
	if err := r.agent.WaitReady(ctx, m); err != nil {
		_ = r.rt.Stop(context.WithoutCancel(ctx), m)
		return nil, eg, fmt.Errorf("wait ready for %q: %w%s", id, err, r.diagnose(m))
	}
	if err := r.agent.Provision(ctx, m, ports.GuestSpec{
		SandboxID:   id,
		Hostname:    id,
		Network:     eg,
		ImageConfig: art.ImageConfig,
		GIDPolicy:   policy,
		DNS:         dns,
	}); err != nil {
		_ = r.rt.Stop(context.WithoutCancel(ctx), m)
		return nil, eg, fmt.Errorf("provision %q: %w", id, err)
	}
	return m, eg, nil
}

func (r *realMode) stop(ctx context.Context, m ports.Machine, att domain.Attachment) error {
	stopErr := r.rt.Stop(ctx, m)
	// Detach whatever Stop did: a netns and TAP must not outlive a VMM that
	// refused to die.
	detachErr := r.net.Detach(context.WithoutCancel(ctx), att)
	return errors.Join(stopErr, detachErr)
}

func (r *realMode) exec(ctx context.Context, m ports.Machine, cmd ports.Command) (ports.ExecResult, error) {
	return r.agent.Exec(ctx, m, cmd)
}

// diagnose returns the runtime's report for a machine that just failed, so the
// evidence survives the compensation that removes its jail tree.
func (r *realMode) diagnose(m ports.Machine) string {
	if report := r.rt.Diagnose(m); report != "" {
		return "\n" + report
	}
	return ""
}

var _ bootMode = (*realMode)(nil)
