package resumespike

import (
	"context"
	"errors"
	"fmt"

	"aiboxd/internal/composition/wiring"
	"aiboxd/internal/contexts/sandbox"
	"aiboxd/internal/shared/image"
)

// This file is the real backend: mode over the SAME adapters and configuration
// the daemon builds. The adapters themselves come from wiring.RealAdapters (see
// runReal), so the uid/gid pair, the TAP owner and the jailer budget cannot drift
// from the daemon's.
//
// What the spike cannot share is the daemon's TOML loader: package main of
// cmd/aiboxd is not importable, so -config is refused rather than accepted and
// ignored, and every value it would carry is a flag here. The one host fact the
// daemon derives and the spike deliberately does not is -dns: it is required,
// because deriving it from resolv.conf would silently repeat the
// systemd-resolved-stub defect the daemon refuses.

// realMode is mode over the real adapters.
type realMode struct {
	adapters wiring.Adapters
	image    image.ImageRef
	memory   sandbox.MemoryMiB
	vcpus    sandbox.VCPUs
	// writable is the per-sandbox disk, minted ONCE by runProbe and reused by
	// both boots. It is set by setWritable before start.
	writable string
}

// newRealMode resolves the values BootSpec needs once. The adapters are already
// constructed by the caller: one sequence builds the host ports, and this type
// only adds the per-run values.
func newRealMode(o *Options, adapters wiring.Adapters) (*realMode, error) {
	ref, err := image.ParseImageRef(o.image)
	if err != nil {
		return nil, fmt.Errorf("-image: %w", err)
	}
	mem, err := sandbox.NewMemoryMiB(orDefault(o.memory, sandbox.MinMemoryMiB))
	if err != nil {
		return nil, fmt.Errorf("-memory: %w", err)
	}
	vcpus, err := sandbox.NewVCPUs(orDefault(o.vcpus, 1))
	if err != nil {
		return nil, fmt.Errorf("-vcpus: %w", err)
	}
	return &realMode{adapters: adapters, image: ref, memory: mem, vcpus: vcpus}, nil
}

// setWritable records the disk both boot cycles must boot from. A path that
// changed between them would make the "kept the disk" claim vacuous.
func (r *realMode) setWritable(path string) { r.writable = path }

func (r *realMode) attach(ctx context.Context, id string) (Attachment, error) {
	return r.adapters.Network.Attach(ctx, id)
}

// start is internal/contexts/sandbox/usecase/create.go's provision order, step for step: Boot, Carrier,
// Egress, WaitReady, Provision.
//
// It returns the attachment Egress produced (it adds HostPeer and HostPeerIP),
// which the caller must keep for Detach: an attachment without the peer leaks
// the veth and the NAT rule for the life of the host.
func (r *realMode) start(ctx context.Context, id string, att Attachment, art Artifact, dns []string,
	policy UserGroupPolicy) (Machine, Attachment, error) {
	if r.writable == "" {
		return nil, att, errors.New("the writable path is unset: runProbe must mint it before start")
	}

	m, err := r.adapters.Runtime.Boot(ctx, sandbox.BootSpec{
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
	if err := r.adapters.Network.Carrier(ctx, att); err != nil {
		_ = r.adapters.Runtime.Stop(context.WithoutCancel(ctx), m)
		return nil, att, fmt.Errorf("wait for carrier for %q: %w%s", id, err, r.diagnose(m))
	}
	eg, err := r.adapters.Network.Egress(ctx, att)
	if err != nil {
		_ = r.adapters.Runtime.Stop(context.WithoutCancel(ctx), m)
		return nil, att, fmt.Errorf("wire egress for %q: %w", id, err)
	}
	if err := r.adapters.Agent.WaitReady(ctx, m); err != nil {
		_ = r.adapters.Runtime.Stop(context.WithoutCancel(ctx), m)
		return nil, eg, fmt.Errorf("wait ready for %q: %w%s", id, err, r.diagnose(m))
	}
	if err := r.adapters.Agent.Provision(ctx, m, sandbox.GuestSpec{
		SandboxID:   id,
		Hostname:    id,
		Network:     eg,
		ImageConfig: art.ImageConfig,
		GIDPolicy:   policy,
		DNS:         dns,
	}); err != nil {
		_ = r.adapters.Runtime.Stop(context.WithoutCancel(ctx), m)
		return nil, eg, fmt.Errorf("provision %q: %w", id, err)
	}
	return m, eg, nil
}

func (r *realMode) stop(ctx context.Context, m Machine, att Attachment) error {
	stopErr := r.adapters.Runtime.Stop(ctx, m)
	// Detach whatever Stop did: a netns and TAP must not outlive a VMM that
	// refused to die.
	detachErr := r.adapters.Network.Detach(context.WithoutCancel(ctx), att)
	return errors.Join(stopErr, detachErr)
}

func (r *realMode) exec(ctx context.Context, m Machine, cmd Command) (ExecResult, error) {
	return r.adapters.Agent.Exec(ctx, m, cmd)
}

// diagnose returns the runtime's report for a machine that just failed, so the
// evidence survives the compensation that removes its jail tree. The runtime port
// has no Diagnose, so the report is read off the concrete adapter when the wiring
// happens to be the Firecracker one; any other adapter simply has none.
func (r *realMode) diagnose(m Machine) string {
	type diagnoser interface{ Diagnose(Machine) string }
	if d, ok := r.adapters.Runtime.(diagnoser); ok {
		if report := d.Diagnose(m); report != "" {
			return "\n" + report
		}
	}
	return ""
}

var _ mode = (*realMode)(nil)
