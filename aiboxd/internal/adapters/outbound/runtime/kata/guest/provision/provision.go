package provision

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	"aiboxd/internal/adapters/outbound/runtime/kata/protocols"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/adapters/outbound/runtime/kata/transport"
	"aiboxd/internal/domain/sandbox/model"
	"aiboxd/internal/domain/sandbox/ports"
	"context"
	"fmt"

	"google.golang.org/protobuf/types/known/emptypb"
)

// Deps are the seams Run uses. Verb names the calling verb in error messages,
// Ref is the machine ref rendered in them, and the function fields default to
// the payload builders when nil.
type Deps struct {
	Verb           string
	Ref            model.MachineRef
	Dial           func(context.Context, ports.Machine) (*transport.Client, error)
	CreateSandbox  func(sandboxID, hostname string, resolvers []string) (*agentgrpc.CreateSandboxRequest, error)
	ImageContainer func(containerID string) (*agentgrpc.CreateContainerRequest, error)
}

// Run creates the guest side of one booted VM, in the order the demo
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
func Run(ctx context.Context, m ports.Machine, spec ports.GuestSpec, deps Deps) error {
	createSandbox := deps.CreateSandbox
	if createSandbox == nil {
		createSandbox = payload.CreateSandboxChecked
	}
	req, err := createSandbox(spec.SandboxID, spec.Hostname, spec.DNS)
	if err != nil {
		return fmt.Errorf("%s machine %d: %w", deps.Verb, deps.Ref, err)
	}

	// Build and validate the network payloads BEFORE dialling or sending any
	// RPC: a malformed attachment must be refused locally, not inside the
	// guest after CreateSandbox has already mutated it.
	iface, err := payload.UpdateInterface(spec.Network)
	if err != nil {
		return fmt.Errorf("%s machine %d: %w", deps.Verb, deps.Ref, err)
	}
	routes, err := payload.UpdateRoutes(spec.Network)
	if err != nil {
		return fmt.Errorf("%s machine %d: %w", deps.Verb, deps.Ref, err)
	}

	imageContainer := deps.ImageContainer
	if imageContainer == nil {
		imageContainer = func(containerID string) (*agentgrpc.CreateContainerRequest, error) {
			var limits *payload.ResourceLimits
			if spec.Resources != nil {
				limits = &payload.ResourceLimits{
					MemoryBytes:     int64(spec.Resources.MemoryMiB) * 1024 * 1024,
					CPUQuotaMicros:  int64(spec.Resources.VCPUs) * payload.DefaultCPUPeriodMicros,
					CPUPeriodMicros: payload.DefaultCPUPeriodMicros,
					PidsLimit:       spec.Resources.PidsLimit,
				}
			}
			return payload.CreateContainerFromImage(containerID, spec.ImageConfig,
				payload.SpecRequest{GIDPolicy: spec.GIDPolicy, Resources: limits, Env: model.MergeEnv(spec.Env, nil)})
		}
	}

	c, err := deps.Dial(ctx, m)
	if err != nil {
		return fmt.Errorf("%s machine %d: %w", deps.Verb, deps.Ref, err)
	}
	defer func() { _ = c.Close() }()

	if err := provisionOn(ctx, c, req, iface, routes, imageContainer); err != nil {
		return fmt.Errorf("%s machine %d: %w", deps.Verb, deps.Ref, err)
	}
	return nil
}

// provisionOn runs the provisioning sequence over an already-dialled connection.
//
// The requests are built by the payload builders and passed in verbatim, so
// this function never constructs a payload of its own; it owns only the RPC
// ORDER, which is the part that must not be re-derived. Run builds and
// validates the network payloads before dialling, so no malformed attachment
// can reach a state-changing RPC.
//
// The real container's request comes from realContainer, which is why it is a
// parameter and not a call to CreateContainer here: the image config (and the
// gid policy acting on its User) belongs to the caller, and building the
// container from a zero config is exactly the bug this parameter makes
// impossible to reintroduce silently.
func provisionOn(ctx context.Context, c *transport.Client, req *agentgrpc.CreateSandboxRequest,
	iface *agentgrpc.UpdateInterfaceRequest, routes *agentgrpc.UpdateRoutesRequest,
	realContainer func(containerID string) (*agentgrpc.CreateContainerRequest, error)) error {
	// Empty is the response message ttrpc unmarshals a successful void reply
	// into. It cannot be a bare struct{}: ttrpc refuses an unknown type with
	// "cannot unmarshal into unknown type". emptypb.Empty is exactly what the
	// generated stubs declare for these methods (agent_ttrpc.pb.go:13-30,
	// e.g. CreateSandbox returns *emptypb.Empty), so the adapter answers in
	// the same shape the generated client would.
	var empty emptypb.Empty

	sandboxID := req.GetSandboxId()

	if err := c.Call(ctx, payload.AgentService, "CreateSandbox", req, &empty); err != nil {
		return fmt.Errorf("create sandbox %q: %w", sandboxID, err)
	}

	// Firecracker has no DHCP, so the guest NIC is addressed here, from the
	// attachment the VM was actually booted with — never a re-derivation.
	if err := c.Call(ctx, payload.AgentService, "UpdateInterface", iface, &protocols.Interface{}); err != nil {
		return fmt.Errorf("update interface for sandbox %q: %w", sandboxID, err)
	}
	if err := c.Call(ctx, payload.AgentService, "UpdateRoutes", routes, &agentgrpc.Routes{}); err != nil {
		return fmt.Errorf("update routes for sandbox %q: %w", sandboxID, err)
	}

	// Pause container first: it creates the pid namespace the real container
	// joins. Start is a separate RPC from Create; an unstarted pause container
	// registers nothing, so both are sequenced before the real container.
	pause := payload.PauseContainer()
	if err := c.Call(ctx, payload.AgentService, "CreateContainer", pause, &empty); err != nil {
		return fmt.Errorf("create pause container for sandbox %q: %w", sandboxID, err)
	}
	start := &agentgrpc.StartContainerRequest{ContainerId: pause.GetContainerId()}
	if err := c.Call(ctx, payload.AgentService, "StartContainer", start, &empty); err != nil {
		return fmt.Errorf("start pause container for sandbox %q: %w", sandboxID, err)
	}

	// The real container is built from the image config the app supplied, not
	// from a placeholder argv. A named user or an unrepresentable image is an
	// error here, BEFORE any state-changing RPC for it is sent: CreateContainer
	// and StartContainer below are the only mutations this branch can make, so
	// refusing here leaves the guest with a sandbox and a pause container and
	// no half-configured real one.
	real, err := realContainer(payload.ContainerID)
	if err != nil {
		return fmt.Errorf("build the container for sandbox %q: %w", sandboxID, err)
	}
	if err := c.Call(ctx, payload.AgentService, "CreateContainer", real, &empty); err != nil {
		return fmt.Errorf("create container for sandbox %q: %w", sandboxID, err)
	}
	start = &agentgrpc.StartContainerRequest{ContainerId: payload.ContainerID}
	if err := c.Call(ctx, payload.AgentService, "StartContainer", start, &empty); err != nil {
		return fmt.Errorf("start container for sandbox %q: %w", sandboxID, err)
	}
	return nil
}
