package usecase

import (
	"context"
	"fmt"

	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
)

// guestProvisioner is the one side-effecting sequence both create and resume run
// against a freshly booted VM: boot paths recorded, carrier awaited, egress
// wired, agent waited on, guest provisioned, exec identity recorded.
//
// It is a STRUCT rather than a free function because the resume prefix has to
// leave what it already did in it: the artifact (for the image config), the
// reader for Runtime.Diagnose, the machine it booted, and the attachment Egress
// returned. A function that took all four as parameters would make every call
// site pass values it does not own.
//
// The guest verb is a FIELD (provision/resume), not a flag, so neither caller can
// pick the other's: create provisions a machine minted from an image, resume
// re-provisions a machine booted from a preserved disk, and the two differ at the
// agent even though every step around it is the same.
type guestProvisioner struct {
	deps ports.Deps

	// sandboxID is the aggregate's id, used for the guest's own identity and for
	// the error messages.
	sandboxID string
	// image is the sandbox's image, for Materialize on the create path.
	image image.ImageRef
	// art is the artifact the sandbox boots from: its kernel, guest rootfs,
	// writable path and image config.
	art ports.Artifact
	// gid and dns are the operator's decisions, carried to the guest verbatim.
	gid kernel.UserGroupPolicy
	dns []string

	// provision is GuestAgent.Provision for create and GuestAgent.Resume for
	// resume.
	provision func(ctx context.Context, m ports.Machine, spec ports.GuestSpec) error
	// diagnose appends a runtime report to a post-boot failure, or "" when the
	// runtime cannot report.
	diagnose func(m ports.Machine) string

	// machine is the handle Boot returned; nil once nothing is resident.
	machine ports.Machine
}

// guestSpec is what the agent is told about the sandbox it belongs to. It is the
// same for create and resume because it describes the SANDBOX, not the boot: the
// hostname is the sandbox id (a fresh guest must be renamed to it), the
// attachment is the one this VM was actually booted with, and the image config,
// gid policy and resolver list are the operator's choices re-sent because a fresh
// guest starts with none of them.
func (p *guestProvisioner) guestSpec(sb *model.Sandbox, att model.Attachment) ports.GuestSpec {
	return ports.GuestSpec{
		SandboxID: p.sandboxID,
		Hostname:  p.sandboxID,
		Network:   att,
		Resources: &model.Resources{MemoryMiB: sb.MemoryMiB(), VCPUs: sb.VCPUs()},
		// The config comes from the artifact materialised for THIS sandbox, not
		// from a second registry read and not from a default: the store is the
		// only place the image config is reachable, and passing it here is what
		// makes the container spec (and the -gid-policy that acts on its
		// uid-only User form) describe the image that was actually unpacked.
		ImageConfig: p.art.ImageConfig,
		// The policy travels WITH the config: the config's uid-only User form is
		// what the policy decides a gid for, so handing the builder one without
		// the other would leave it on the zero value (GIDRoot) while the
		// operator asked for -gid-policy=from-uid.
		GIDPolicy: p.gid,
		// The resolver list travels on the spec for the same reason: the guest's
		// network is configured from this one value, and the addresses were
		// chosen once at startup. Re-deriving them anywhere below would make a
		// sandbox's resolver depend on where the code happens to run.
		DNS: p.dns,
		Env: sb.Env(),
	}
}

// runBooted executes the steps every booted sandbox shares, in order, returning
// the attachment the aggregate must record and the machine handle.
//
// On failure the caller owns the compensation: the returned handle is set as soon
// as Boot succeeded, so a caller can stop it. Nothing here compensates because
// create's compensation (Release the artifact, Discard the clone) and resume's
// (DiscardWritable only, keep the preserved snapshot) are deliberately different.
//
// THE GUEST CLOCK JUMPED. A resume boots a NEW VM, so the guest's monotonic clock
// restarts at zero and its wall clock resumes from the host's current time: a
// process that recorded "uptime" before the stop sees a value smaller than
// before, and a timestamp taken after the resume can be later than the wall-clock
// instant the sandbox was stopped. Filesystem timestamps are the host clock's on
// both boots, so mtime ordering across a resume is preserved; in-guest uptime is
// not, and nothing here pretends otherwise.
func (p *guestProvisioner) runBooted(ctx context.Context, sb *model.Sandbox, att model.Attachment) (model.Attachment, ports.Machine, error) {
	machine, err := p.deps.Runtime.Boot(ctx, ports.BootSpec{
		SandboxID:  sb.ID(),
		VCPUs:      sb.VCPUs(),
		MemoryMiB:  sb.MemoryMiB(),
		KernelPath: p.art.KernelPath,
		RootFSPath: p.art.RootFSPath,
		// The console paths are JAIL-RELATIVE FILE NAMES, not host paths. The
		// runtime owns the mapping: serial.log is written inside the jail root
		// (it is the config's serial_out_path) and fc-stderr.log is the jailer's
		// own stderr, beside root/ — two different bases. A caller that passed
		// host paths here pointed the console scanner at files the VMM never
		// writes. The adapter roots each name; this package only names the files.
		WritablePath:    p.art.WritablePath,
		Network:         att,
		ConsoleLogPaths: []string{"fc-stderr.log", "serial.log"},
	})
	if err != nil {
		return att, nil, fmt.Errorf("boot %q: %w", sb.ID(), err)
	}
	p.machine = machine
	if err := sb.SetMachineRef(machine.Ref()); err != nil {
		// The boot's state is what makes a machine ref recordable, and runBooted
		// only runs in Booting or Ready; a refusal means the aggregate moved
		// underneath the boot, and the handle must not be left unreferenced.
		return att, machine, fmt.Errorf("record the machine for %q: %w", sb.ID(), err)
	}
	p.deps.Machines.Put(machine)

	// Post-boot waits can fail because the VMM died after it wrote its pid file,
	// so the error carries the evidence while it still exists. Runtime.Diagnose
	// is optional — a runtime that does not implement it simply contributes
	// nothing.
	//
	// The TAP carries traffic only once the VMM holds its tun fd (the LOWER_UP
	// flag), which is why this is here and not in Attach: before Boot there is
	// no holder, so the wait could only expire. It sits before WaitReady
	// because a guest whose NIC never carried is not one to provision.
	if err := p.deps.Network.Carrier(ctx, att); err != nil {
		return att, machine, fmt.Errorf("wait for carrier for %q: %w%s", sb.ID(), err, p.diagnoseOf(machine))
	}

	// Egress after Carrier: the NIC must be carrying before it is worth NATing,
	// and before the agent is provisioned so a guest that cannot reach the
	// internet/dns fails here, loudly, instead of booting Ready and failing at
	// the first name lookup.
	//
	// The attachment Egress returns carries the host veth, and the AGGREGATE copy
	// is updated with it: Detach receives the stored attachment, so an
	// attachment recorded without the peer leaks the veth and the NAT rule for
	// the life of the host. A failure leaves the veth unwound by Egress itself.
	att, err = p.deps.Network.Egress(ctx, att)
	if err != nil {
		return att, machine, fmt.Errorf("wire egress for %q: %w", sb.ID(), err)
	}
	if err := sb.Attach(att); err != nil {
		return att, machine, fmt.Errorf("record egress for %q: %w", sb.ID(), err)
	}

	if err := p.deps.GuestAgent.WaitReady(ctx, machine); err != nil {
		return att, machine, fmt.Errorf("wait ready for %q: %w%s", sb.ID(), err, p.diagnoseOf(machine))
	}
	// Waited on first (liveness), then provisioned exactly once. The order is
	// the contract: provisioning an agent that has not answered health would
	// send creation RPCs into a guest that may not be serving, and a repeat
	// would re-send what the guest rejects. On the resume path the guest is
	// FRESH (an empty sandbox and container map), which is why Resume re-runs
	// exactly these creation RPCs rather than restoring anything.
	if err := p.provision(ctx, machine, p.guestSpec(sb, att)); err != nil {
		return att, machine, fmt.Errorf("provision %q: %w", sb.ID(), err)
	}

	// Record the identity the container was CREATED with so every later exec
	// runs as the same user. This is the same call the container spec makes
	// (internal/adapters/outbound/runtime/kata/payload/payload_spec.go:69 calls ImageConfig.UserIDs with this policy), with the
	// same inputs, so the two cannot disagree — which was the defect: the
	// container's init process honoured USER, and execProcess hardcoded 0:0, so
	// fs/* and cmd/* ran as root inside a container that had not.
	//
	// A resolution failure is a provisioning failure, not a silently-root exec:
	// an unparseable USER is the image's problem and the sandbox should not exist
	// with commands that quietly escalate.
	uid, gid, err := p.art.ImageConfig.UserIDs(p.gid)
	if err != nil {
		return att, machine, fmt.Errorf("resolve user for %q: %w", sb.ID(), err)
	}
	p.deps.Machines.PutUser(machine.Ref(), ports.UserIDs{UID: uid, GID: gid})
	return att, machine, nil
}

// diagnoseOf returns the runtime's report for a machine that has just failed,
// formatted for appending to an error, or "" when the runtime cannot report.
//
// The report exists because a failure path may delete its own evidence: create's
// compensation removes the per-sandbox directory, which is where the VMM's stderr
// and the guest console live. Once CreateSandbox returns, there is nothing left
// on the host to read, so whatever explains the failure has to be in the error.
func (p *guestProvisioner) diagnoseOf(m ports.Machine) string {
	if p.diagnose == nil || m == nil {
		return ""
	}
	return p.diagnose(m)
}

// runtimeDiagnose returns deps.Runtime's report for m, or nil when the runtime
// cannot report. It is the closure both use cases hand their provisioner.
func runtimeDiagnose(deps ports.Deps) func(ports.Machine) string {
	d, ok := deps.Runtime.(ports.Diagnoser)
	if !ok {
		return nil
	}
	return func(m ports.Machine) string {
		if m == nil {
			return ""
		}
		if report := d.Diagnose(m); report != "" {
			return "\n" + report
		}
		return ""
	}
}

// requireResolver refuses a guest with no nameserver before anything is booted.
//
// The rule is stated once and shared with resume, because both paths provision a
// fresh guest from an empty network configuration: a resume whose fresh netns has
// no resolver would boot Ready and fail every name lookup, exactly as a create
// would.
func requireResolver(dns []string) error {
	if len(dns) == 0 {
		return fmt.Errorf("%w: pass -dns with the nameserver(s) the guest should use "+
			"(the systemd-resolved stub on 127.0.0.53 cannot be reached from a sandbox "+
			"network namespace), or set AIBOXD_DNS", ErrNoResolver)
	}
	return nil
}
