package guest

import (
	"aiboxd/internal/runtime/kata/payload"
	"aiboxd/internal/runtime/kata/protocols"
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"aiboxd/internal/runtime/kata/transport"
	"aiboxd/internal/sandbox/model"
	"aiboxd/internal/sandbox/ports"
	"context"
	"fmt"

	"google.golang.org/protobuf/types/known/emptypb"
)

// Provision creates the guest side of one booted VM, in the order the demo
// proved (demo/agent-probe/main.go:84-148):
//
//  1. CreateSandbox — the agent must know its sandbox before any
//     container or network call; CreateSandboxRequest carries no Interfaces or
//     Routes field (agent.pb.go:2015-2037), so the network is
//     pushed separately.
//  2. UpdateInterface then UpdateRoutes — the default route is meaningless
//     until eth0 has an address, so the interface goes first and a failure
//     aborts.
//  3. CreateContainer(pause) then StartContainer(pause). The pause container
//     registers the shared pid namespace; it must not set SandboxPidns, because
//     it is the one creating the namespace.
//  4. CreateContainer(real) with SandboxPidns, then StartContainer(real). The
//     real container joins the pause container's namespace with setns(2);
//     created the other way round the agent fails with EINVAL joining pidns and
//     then ENOMEM forking from its multithreaded runtime.
//
// Every step is sequenced rather than concurrent because each one is a
// precondition of the next; nothing here is independent.
//
// The sandbox identity comes from spec, i.e. from the application, not from the
// machine: the machine ref is a host-side handle, while spec.SandboxID is the
// id the client and the API already use. It used to be strconv.Itoa(m.Ref()),
// which named the guest after a pid the caller had never seen.
//
// It is NOT idempotent (command.Agent.Provision): the caller calls it once per
// machine, after WaitReady.
//
// A GuestSpec with no resolvers is REFUSED (CreateSandboxChecked), and the
// refusal is the LAST hop of the same rule the app applies before anything
// boots: a guest with an empty resolv.conf comes up Ready and then fails every
// name lookup with "bad address", which reads as a network fault. The payload
// builder owns the refusal so no adapter can send the DNS-less request.
func (a *Agent) Provision(ctx context.Context, m ports.Machine, spec ports.GuestSpec) error {
	req, err := payload.CreateSandboxChecked(spec.SandboxID, spec.Hostname, spec.DNS)
	if err != nil {
		return fmt.Errorf("provision machine %d: %w", m.Ref(), err)
	}
	return a.provisionLocked(ctx, m, req, spec, "provision")
}

// Resume provisions a FRESHLY BOOTED VM from a preserved writable disk.
//
// It sends the SAME sequence as Provision, on purpose: a filesystem-only resume
// boots a new VM, and the fresh guest agent's sandbox and container maps are
// empty. There is no in-guest state to "resume" — what was resumed is the disk
// (the VMM boots it as vdb), so the guest must be provisioned from scratch
// exactly as a create would.
//
// It is a distinct method rather than a flag on Provision because the CALLER's
// decision differs: create provisions a machine minted from an image, resume
// provisions one booted from a snapshot. The shared body is provisionLocked, so
// the RPC order cannot drift between the two verbs.
//
// ALREADY-EXISTS IS NOT IGNORED. A fresh guest answers AlreadyExists only when it
// was NOT fresh — a retry against a live guest, or a VM that was never stopped.
// Reporting that as success would provision a container over a running one, which
// is the non-idempotency Provision documents; provisioning and resuming are both
// not idempotent and the caller owns calling each once (command.Agent).
func (a *Agent) Resume(ctx context.Context, m ports.Machine, spec ports.GuestSpec) error {
	req, err := payload.CreateSandboxChecked(spec.SandboxID, spec.Hostname, spec.DNS)
	if err != nil {
		return fmt.Errorf("resume machine %d: %w", m.Ref(), err)
	}
	return a.provisionLocked(ctx, m, req, spec, "resume")
}

// provisionLocked dials, runs provisionOn and closes, for both Provision and
// Resume.
//
// It exists so the verbs differ only in their NAME and their error prefix: the
// request builder (CreateSandboxChecked), the provisioning body (provisionOn) and
// the container builder (imageContainer) are one implementation, which is what
// makes "Resume sends Provision's exact sequence" a property of the code rather
// than a promise in two comments.
func (a *Agent) provisionLocked(ctx context.Context, m ports.Machine, req *agentgrpc.CreateSandboxRequest,
	spec ports.GuestSpec, verb string) error {
	c, err := a.dial(ctx, m)
	if err != nil {
		return fmt.Errorf("%s machine %d: %w", verb, m.Ref(), err)
	}
	defer func() { _ = c.Close() }()

	if err := provisionOn(ctx, c, req, spec.Network, imageContainer(spec)); err != nil {
		return fmt.Errorf("%s machine %d: %w", verb, m.Ref(), err)
	}
	return nil
}

// imageContainer builds the real container's request from the image config the
// app supplied.
//
// It exists as the seam between Provision and provisionOn so the latter keeps
// its job — the RPC ORDER — and does not grow an opinion about how a container
// is described. The error is the builder's: a named user or an empty command
// means no request, and Provision then sends nothing rather than a container
// running as a user the image did not ask for.
func imageContainer(spec ports.GuestSpec) func(sandboxID, containerID string, att model.Attachment) (*agentgrpc.CreateContainerRequest, error) {
	return func(sandboxID, containerID string, att model.Attachment) (*agentgrpc.CreateContainerRequest, error) {
		return payload.CreateContainerFromImage(sandboxID, containerID, att, spec.ImageConfig,
			payload.SpecRequest{GIDPolicy: spec.GIDPolicy})
	}
}

// provisionOn runs the provisioning sequence over an already-dialled connection.
//
// The request is built by the payload builders and passed in verbatim, so this
// function never constructs a payload of its own; it owns only the RPC ORDER,
// which is the part that must not be re-derived.
//
// The real container's request comes from realContainer, which is why it is a
// parameter and not a call to CreateContainer here: the image config (and the
// gid policy acting on its User) belongs to the caller, and building the
// container from a zero config is exactly the bug this parameter makes
// impossible to reintroduce silently.
//
// The attachment comes from the GuestSpec rather than from the machine: what is
// configured in the guest must be the network the caller actually gave, never a
// re-derivation.
func provisionOn(ctx context.Context, c *transport.Client, req *agentgrpc.CreateSandboxRequest, att model.Attachment,
	realContainer func(sandboxID, containerID string, att model.Attachment) (*agentgrpc.CreateContainerRequest, error)) error {
	// Empty is the response message ttrpc unmarshals a successful void reply
	// into. It cannot be a bare struct{}: ttrpc refuses an unknown type with
	// "cannot unmarshal into unknown type". emptypb.Empty is exactly what the
	// generated stubs declare for these methods (agent_ttrpc.pb.go:13-30,
	// e.g. CreateSandbox returns *emptypb.Empty), so the adapter answers in
	// the same shape the generated client would.
	var empty emptypb.Empty

	sandboxID := req.GetSandboxId()

	if err := c.Call(ctx, agentService, "CreateSandbox", req, &empty); err != nil {
		return fmt.Errorf("create sandbox %q: %w", sandboxID, err)
	}

	// Firecracker has no DHCP, so the guest NIC is addressed here, from the
	// attachment the VM was actually booted with — never a re-derivation.
	if err := c.Call(ctx, agentService, "UpdateInterface", payload.UpdateInterface(att), &protocols.Interface{}); err != nil {
		return fmt.Errorf("update interface for sandbox %q: %w", sandboxID, err)
	}
	routes, err := payload.UpdateRoutes(att)
	if err != nil {
		return fmt.Errorf("update routes for sandbox %q: %w", sandboxID, err)
	}
	if err := c.Call(ctx, agentService, "UpdateRoutes", routes, &agentgrpc.Routes{}); err != nil {
		return fmt.Errorf("update routes for sandbox %q: %w", sandboxID, err)
	}

	// Pause container first: it creates the pid namespace the real container
	// joins. Start is a separate RPC from Create; an unstarted pause container
	// registers nothing, so both are sequenced before the real container.
	pause := payload.PauseContainer(sandboxID)
	if err := c.Call(ctx, agentService, "CreateContainer", pause, &empty); err != nil {
		return fmt.Errorf("create pause container for sandbox %q: %w", sandboxID, err)
	}
	start := &agentgrpc.StartContainerRequest{ContainerId: pause.GetContainerId()}
	if err := c.Call(ctx, agentService, "StartContainer", start, &empty); err != nil {
		return fmt.Errorf("start pause container for sandbox %q: %w", sandboxID, err)
	}

	// The real container is built from the image config the app supplied, not
	// from a placeholder argv. A named user or an unrepresentable image is an
	// error here, BEFORE any state-changing RPC for it is sent: CreateContainer
	// and StartContainer below are the only mutations this branch can make, so
	// refusing here leaves the guest with a sandbox and a pause container and
	// no half-configured real one.
	real, err := realContainer(sandboxID, containerID, att)
	if err != nil {
		return fmt.Errorf("build the container for sandbox %q: %w", sandboxID, err)
	}
	if err := c.Call(ctx, agentService, "CreateContainer", real, &empty); err != nil {
		return fmt.Errorf("create container for sandbox %q: %w", sandboxID, err)
	}
	start = &agentgrpc.StartContainerRequest{ContainerId: containerID}
	if err := c.Call(ctx, agentService, "StartContainer", start, &empty); err != nil {
		return fmt.Errorf("start container for sandbox %q: %w", sandboxID, err)
	}
	return nil
}
