package tests

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/image"

	"aiboxd/internal/adapters/outbound/network"

	"aiboxd/internal/domain/command"
)

func TestCreateSandboxHappyPath(t *testing.T) {
	h := newSupport()

	sb, err := h.creater().CreateSandbox(context.Background(), validCreateCommand())
	if err != nil {
		t.Fatalf("sandbox.CreateSandbox: %v", err)
	}

	wantOrder := []string{
		// Writable comes straight after Materialize and before anything boots:
		// the guest boots on its own image (vda) and the per-sandbox clone is
		// vdb, so a sandbox without one must not reach Boot. It after
		// Materialize because the clone source is Materialize's image.
		"artifact.Materialize",
		"artifact.Writable",
		"network.Attach",
		"runtime.Boot",
		"network.Carrier",
		// Egress after Carrier (the NIC must carry before it is NATed) and
		// before the agent is provisioned (a guest with no route out must fail
		// here, not on its first name lookup).
		"network.Egress",
		"agent.WaitReady",
		"agent.Provision",
	}
	if got := h.calls(); !reflect.DeepEqual(got, wantOrder) {
		t.Fatalf("call order = %v, want %v", got, wantOrder)
	}
	if sb.State() != sandbox.StateReady {
		t.Fatalf("state = %v, want Ready", sb.State())
	}
	if sb.ID() != "sb-1" {
		t.Fatalf("id = %q, want sb-1 from the id generator", sb.ID())
	}
	if sb.MachineRef() == 0 {
		t.Fatal("machine ref not recorded from the booted machine")
	}
	att := sb.Attachment()
	if att == nil {
		t.Fatal("attachment not recorded")
	}
	// The aggregate carries what Egress RETURNED, which is the pre-egress
	// attachment plus the host peer. Comparing against Attach's value would
	// require Detach to be handed a veth-less attachment, and the veth would
	// then leak: the aggregate must be the superset.
	if got := h.network.Attached(); len(got) != 1 || att.NetworkID() != got[0].NetworkID() || att.TAP() != got[0].TAP() {
		t.Fatalf("aggregate attachment = %+v, network returned %+v", att, got)
	}
	if att.HostPeer() == "" || att.HostPeerIP() == "" {
		t.Fatalf("aggregate attachment has no host peer (%+v); Detach cannot find the veth",
			att)
	}
}

// TestAppCallsWaitReadyThenProvision pins the boot-path contract the port split
// exists for: the agent is waited on first (liveness), then provisioned exactly
// once (creates the sandbox and its containers). Swapping them would provision a
// guest that may not be serving yet, and repeating either would re-send
// provisioning RPCs the guest rejects.
//
// The call labels come from the shared fake recorder, so this also proves the
// fake and the use case agree on the ordering vocabulary.
func TestAppCallsWaitReadyThenProvision(t *testing.T) {
	h := newSupport()

	if _, err := h.creater().CreateSandbox(context.Background(), validCreateCommand()); err != nil {
		t.Fatalf("sandbox.CreateSandbox: %v", err)
	}

	var agentCalls []string
	for _, call := range h.calls() {
		if call == "agent.WaitReady" || call == "agent.Provision" {
			agentCalls = append(agentCalls, call)
		}
	}
	want := []string{"agent.WaitReady", "agent.Provision"}
	if !reflect.DeepEqual(agentCalls, want) {
		t.Fatalf("agent calls = %v, want %v (health before provisioning, each exactly once)", agentCalls, want)
	}
	if n := h.agent.ReadyCalls(); n != 1 {
		t.Fatalf("WaitReady called %d times, want exactly once", n)
	}
	if n := h.agent.ProvisionCalls(); n != 1 {
		t.Fatalf("Provision called %d times, want exactly once", n)
	}
}

// TestAppCompensatesWhenProvisionFails mirrors the failed-WaitReady
// compensation: a Provision failure is a creation failure, so the machine handle
// must be released, the netns detached, the artifact released and the aggregate
// left Failed rather than Ready.
func TestAppCompensatesWhenProvisionFails(t *testing.T) {
	provisionErr := errors.New("provision exploded")
	h := newSupport()
	h.agent.FailProvision(provisionErr)

	sb, err := h.creater().CreateSandbox(context.Background(), validCreateCommand())
	if !errors.Is(err, provisionErr) {
		t.Fatalf("err = %v, want errors.Is(_, %v)", err, provisionErr)
	}
	if sb == nil {
		t.Fatal("sandbox = nil; a failed creation must still return the Failed aggregate")
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}

	wantCalls := []string{
		"artifact.Materialize",
		"artifact.Writable",
		"network.Attach",
		"runtime.Boot",
		"network.Carrier",
		"network.Egress",
		"agent.WaitReady",
		"agent.Provision",
		"runtime.Stop",
		"network.Detach",
		"artifact.Release",
		// The per-sandbox clone is per SANDBOX, so Release (per ref) does not
		// cover it: the compensation removes it explicitly, last.
		"artifact.Discard",
	}
	if got := h.calls(); !reflect.DeepEqual(got, wantCalls) {
		t.Fatalf("call order:\n got %v\nwant %v", got, wantCalls)
	}

	ref := sb.MachineRef()
	if ref == 0 {
		t.Fatal("sandbox carries no machine ref; it never booted")
	}
	if _, err := h.deps().Machines.Get(ref); err == nil {
		t.Fatalf("machine %v is still resident in sandbox.Deps.Machines after a failed Provision", ref)
	}
	if stops := h.runtime.Stops(); len(stops) != 1 {
		t.Fatalf("stops = %v, want exactly one", stops)
	}
	if len(h.network.Detached()) != 1 {
		t.Fatal("netns was not detached after a failed Provision")
	}
	if len(h.artifacts.Released()) != 1 {
		t.Fatal("artifact was not released after a failed Provision")
	}
}

func TestCreateSandboxValidationFailsBeforeAnySideEffect(t *testing.T) {
	tests := []struct {
		name string
		mut  func(*sandbox.CreateCommand)
		want error
	}{
		{
			name: "missing image",
			mut:  func(c *sandbox.CreateCommand) { c.Image = "" },
			want: image.ErrInvalidImageRef,
		},
		{
			name: "scheme in image",
			mut:  func(c *sandbox.CreateCommand) { c.Image = "http://alpine:3.20" },
			want: image.ErrInvalidImageRef,
		},
		{
			name: "memory below measured floor",
			mut:  func(c *sandbox.CreateCommand) { c.MemoryMiB = sandbox.MinMemoryMiB - 1 },
			want: sandbox.ErrInvalidMemory,
		},
		{
			name: "negative memory",
			mut:  func(c *sandbox.CreateCommand) { c.MemoryMiB = -256 },
			want: sandbox.ErrInvalidMemory,
		},
		{
			name: "negative vcpus",
			mut:  func(c *sandbox.CreateCommand) { c.VCPUs = -1 },
			want: sandbox.ErrInvalidVCPUs,
		},
		{
			name: "invalid explicit id",
			mut:  func(c *sandbox.CreateCommand) { c.ID = "bad id" },
			want: sandbox.ErrInvalidID,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newSupport()
			cmd := validCreateCommand()
			tt.mut(&cmd)

			sb, err := h.creater().CreateSandbox(context.Background(), cmd)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want errors.Is(_, %v)", err, tt.want)
			}
			if sb != nil {
				t.Fatalf("sandbox = %+v, want nil on validation failure", sb)
			}
			if got := h.calls(); len(got) != 0 {
				t.Fatalf("side effects before validation: %v", got)
			}
		})
	}
}

func TestCreateSandboxBootSpecCarriesArtifactsAndAttachment(t *testing.T) {
	h := newSupport()
	sb, err := h.creater().CreateSandbox(context.Background(), validCreateCommand())
	if err != nil {
		t.Fatal(err)
	}
	specs := h.runtime.Specs()
	if len(specs) != 1 {
		t.Fatalf("boot specs = %d, want 1", len(specs))
	}
	spec := specs[0]
	art := h.artifacts.Materialized()[0]
	if spec.SandboxID != sb.ID() {
		t.Fatalf("spec.SandboxID = %q, want %q", spec.SandboxID, sb.ID())
	}
	if spec.KernelPath == "" || spec.RootFSPath == "" {
		t.Fatalf("spec paths not taken from the artifact: %+v", spec)
	}
	if spec.KernelPath != "/fake/artifacts/alpine/vmlinux" {
		t.Fatalf("spec.KernelPath = %q, want the artifact store's path for %v", spec.KernelPath, art)
	}
	if spec.MemoryMiB != sb.MemoryMiB() || spec.VCPUs != sb.VCPUs() {
		t.Fatalf("spec resources = %v/%v, want %v/%v", spec.MemoryMiB, spec.VCPUs, sb.MemoryMiB(), sb.VCPUs())
	}
	if spec.Network.NetworkID() != sb.Attachment().NetworkID() || spec.Network.TAP() != sb.Attachment().TAP() {
		t.Fatalf("spec.Network = %+v, want the aggregate attachment %+v", spec.Network, *sb.Attachment())
	}
	// The BOOT spec carries the PRE-egress attachment: egress runs after the
	// VMM holds the tap fd, so the host veth cannot exist when Boot is called.
	// The aggregate then carries the enriched value, which is what Detach gets.
	if spec.Network.HostPeer() != "" {
		t.Errorf("boot spec carries HostPeer %q; the veth is created after Boot", spec.Network.HostPeer())
	}
	if sb.Attachment().HostPeer() == "" {
		t.Error("the aggregate attachment has no HostPeer; Detach would leak the veth and the NAT rule")
	}
	// Readiness must not assume one console file (README constraint 4).
	if len(spec.ConsoleLogPaths) < 2 {
		t.Fatalf("spec.ConsoleLogPaths = %v, want at least two candidate paths", spec.ConsoleLogPaths)
	}
}

func TestCreateSandboxCompensation(t *testing.T) {
	bootErr := errors.New("boot exploded")
	attachErr := errors.New("attach exploded")
	materializeErr := errors.New("materialize exploded")
	readyErr := errors.New("agent never became ready")
	provisionErr := errors.New("provision exploded")

	tests := []struct {
		name      string
		arrange   func(*support)
		wantCalls []string
		cause     error
	}{
		{
			name:    "artifact failure needs no compensation",
			arrange: func(h *support) { h.artifacts.FailMaterialize(materializeErr) },
			wantCalls: []string{
				"artifact.Materialize",
			},
			cause: materializeErr,
		},
		{
			name:    "attach failure releases the artifact",
			arrange: func(h *support) { h.network.FailAttach(attachErr) },
			wantCalls: []string{
				"artifact.Materialize",
				"artifact.Writable",
				"network.Attach",
				"artifact.Release",
				"artifact.Discard",
			},
			cause: attachErr,
		},
		{
			name:    "boot failure detaches network then releases artifact",
			arrange: func(h *support) { h.runtime.FailBoot(bootErr) },
			wantCalls: []string{
				"artifact.Materialize",
				"artifact.Writable",
				"network.Attach",
				"runtime.Boot",
				"network.Detach",
				"artifact.Release",
				"artifact.Discard",
			},
			cause: bootErr,
		},
		{
			// A carrier timeout happens after the VM booted, so it must tear
			// down exactly what a failed WaitReady tears down: stop the booted
			// machine, detach the still-attached netns, release the artifact.
			// The dedicated assertion is TestCreateFailsWhenCarrierTimesOut.
			name:    "carrier failure stops machine, detaches network, releases artifact",
			arrange: func(h *support) { h.network.FailCarrier(network.ErrCarrierTimeout) },
			wantCalls: []string{
				"artifact.Materialize",
				"artifact.Writable",
				"network.Attach",
				"runtime.Boot",
				"network.Carrier",
				"runtime.Stop",
				"network.Detach",
				"artifact.Release",
				"artifact.Discard",
			},
			cause: network.ErrCarrierTimeout,
		},
		{
			name:    "agent failure stops machine, detaches network, releases artifact",
			arrange: func(h *support) { h.agent.FailReady(readyErr) },
			wantCalls: []string{
				"artifact.Materialize",
				"artifact.Writable",
				"network.Attach",
				"runtime.Boot",
				"network.Carrier",
				"network.Egress",
				"agent.WaitReady",
				"runtime.Stop",
				"network.Detach",
				"artifact.Release",
				"artifact.Discard",
			},
			cause: readyErr,
		},
		{
			// Provision fails after the agent answered health, so the machine
			// is already provisioned-with and must still be torn down exactly
			// as a failed WaitReady tears it down. The dedicated assertion of
			// that path is TestAppCompensatesWhenProvisionFails.
			name:    "provision failure stops machine, detaches network, releases artifact",
			arrange: func(h *support) { h.agent.FailProvision(provisionErr) },
			wantCalls: []string{
				"artifact.Materialize",
				"artifact.Writable",
				"network.Attach",
				"runtime.Boot",
				"network.Carrier",
				"network.Egress",
				"agent.WaitReady",
				"agent.Provision",
				"runtime.Stop",
				"network.Detach",
				"artifact.Release",
				"artifact.Discard",
			},
			cause: provisionErr,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newSupport()
			tt.arrange(h)

			sb, err := h.creater().CreateSandbox(context.Background(), validCreateCommand())
			if !errors.Is(err, tt.cause) {
				t.Fatalf("err = %v, want errors.Is(_, %v)", err, tt.cause)
			}
			if sb == nil {
				t.Fatal("sandbox = nil; a failed creation must still return the Failed aggregate")
			}
			if sb.State() != sandbox.StateFailed {
				t.Fatalf("state = %v, want Failed", sb.State())
			}
			if got := h.calls(); !reflect.DeepEqual(got, tt.wantCalls) {
				t.Fatalf("call order:\n got %v\nwant %v", got, tt.wantCalls)
			}
		})
	}
}

// TestCreateCallsCarrierAfterBootAndBeforeAgentReady pins the one ordering this
// port addition exists for.
//
// A TAP has no carrier until a process holds its tun fd, and that process is
// the VMM. So the carrier wait is only meaningful after Runtime.Boot returned,
// and it must settle the NIC before the agent is asked whether it is serving:
// a guest whose eth0 never carried traffic is not a guest to provision.
//
// Placing it before Boot is not slow, it is impossible: nothing holds the fd,
// so the wait can only expire. The three labels come from the shared fake
// recorder, so this also proves the fake and the use case agree on the order.
func TestCreateCallsCarrierAfterBootAndBeforeAgentReady(t *testing.T) {
	h := newSupport()

	if _, err := h.creater().CreateSandbox(context.Background(), validCreateCommand()); err != nil {
		t.Fatalf("sandbox.CreateSandbox: %v", err)
	}

	index := func(label string) int {
		for i, call := range h.calls() {
			if call == label {
				return i
			}
		}
		return -1
	}
	boot := index("runtime.Boot")
	carrier := index("network.Carrier")
	ready := index("agent.WaitReady")

	if boot < 0 || carrier < 0 || ready < 0 {
		t.Fatalf("boot=%d carrier=%d ready=%d; all three must be called: %v", boot, carrier, ready, h.calls())
	}
	if !(boot < carrier) {
		t.Fatalf("network.Carrier at position %d, runtime.Boot at %d: carrier must follow boot, "+
			"because no process holds the tun fd before boot: %v", carrier, boot, h.calls())
	}
	if !(carrier < ready) {
		t.Fatalf("network.Carrier at position %d, agent.WaitReady at %d: carrier must settle the NIC "+
			"before the agent is asked whether it serves: %v", carrier, ready, h.calls())
	}

	// It waits on the attachment the VM was actually booted with, not a
	// re-derivation: a different value would wait on the wrong link.
	carriers := h.network.Carriers()
	if len(carriers) != 1 {
		t.Fatalf("Carrier called %d times, want exactly 1", len(carriers))
	}
	attached := h.network.Attached()
	if len(attached) != 1 || carriers[0] != attached[0] {
		t.Fatalf("Carrier received %+v, want the attachment Attach returned %+v", carriers[0], attached)
	}
}

// TestCreateFailsWhenCarrierTimesOut: a TAP that never carries means the guest
// has no usable NIC, so the create must fail rather than hand back a Ready
// sandbox. The failure must ride the EXISTING compensation path — the same one
// a failed WaitReady uses — so no half-built VM or namespace is left behind.
func TestCreateFailsWhenCarrierTimesOut(t *testing.T) {
	h := newSupport()
	// A carrier failure after a successful boot: the machine exists and the
	// netns is still attached, so both must be undone.
	h.network.FailCarrier(network.ErrCarrierTimeout)

	sb, err := h.creater().CreateSandbox(context.Background(), validCreateCommand())
	if err == nil {
		t.Fatal("sandbox.CreateSandbox with a carrier timeout = nil error, want a failure")
	}
	if !errors.Is(err, network.ErrCarrierTimeout) {
		t.Fatalf("err = %v, want it to wrap ErrCarrierTimeout", err)
	}
	if sb == nil {
		t.Fatal("sandbox = nil; a failed creation must still return the Failed aggregate")
	}
	if sb.State() != sandbox.StateFailed {
		t.Fatalf("state = %v, want Failed", sb.State())
	}

	// The teardown, asserted rather than inferred: the booted machine was
	// stopped, the attachment was detached, and the artifact was released.
	wantCalls := []string{
		"artifact.Materialize",
		"artifact.Writable",
		"network.Attach",
		"runtime.Boot",
		"network.Carrier",
		"runtime.Stop",
		"network.Detach",
		"artifact.Release",
		"artifact.Discard",
	}
	if got := h.calls(); !reflect.DeepEqual(got, wantCalls) {
		t.Fatalf("call order:\n got %v\nwant %v", got, wantCalls)
	}

	// Disposal proves the same thing from the other side: the booted ref was
	// handed to Stop, and the machine handle was dropped.
	stops := h.runtime.Stops()
	if len(stops) != 1 {
		t.Fatalf("runtime.Stop called %d times, want 1", len(stops))
	}
	if stops[0] != sb.MachineRef() {
		t.Fatalf("stopped %d, want the booted ref %d", stops[0], sb.MachineRef())
	}
	if _, err := h.machines.Get(sb.MachineRef()); err == nil {
		t.Fatal("machine handle still resident after a failed create")
	}
	// And the agent was never asked to serve: nothing is provisioned into a
	// guest with no carrier.
	for _, call := range h.calls() {
		if call == "agent.WaitReady" || call == "agent.Provision" {
			t.Fatalf("carrier failure still reached %s: %v", call, h.calls())
		}
	}
}

func TestCreateSandboxCompensationDetachesTheSameAttachment(t *testing.T) {
	h := newSupport()
	h.agent.FailReady(errors.New("nope"))

	if _, err := h.creater().CreateSandbox(context.Background(), validCreateCommand()); err == nil {
		t.Fatal("expected error")
	}
	attached := h.network.Attached()
	detached := h.network.Detached()
	if len(attached) != 1 || len(detached) != 1 {
		t.Fatalf("attached=%d detached=%d, want 1 each", len(attached), len(detached))
	}
	// Detach must receive what Egress RETURNED, not what Attach returned: the
	// host veth only exists on the enriched value, and Detach finds it there.
	// A compensation that detaches the pre-egress attachment leaks the veth
	// and the NAT rule for the life of the host.
	egressed := h.network.Egresses()
	if len(egressed) != 1 {
		t.Fatalf("Egress calls = %d, want 1", len(egressed))
	}
	if detached[0].HostPeer() == "" {
		t.Fatalf("detached %+v carries no HostPeer; the host veth would leak", detached[0])
	}
	if detached[0].HostPeer() != "vh-"+attached[0].NetworkID() {
		t.Errorf("detached HostPeer = %q, want the veth Egress created for %q",
			detached[0].HostPeer(), attached[0].NetworkID())
	}
}

func TestCreateSandboxCompensationStopsTheBootedMachine(t *testing.T) {
	h := newSupport()
	h.agent.FailReady(errors.New("nope"))

	if _, err := h.creater().CreateSandbox(context.Background(), validCreateCommand()); err == nil {
		t.Fatal("expected error")
	}
	stops := h.runtime.Stops()
	if len(stops) != 1 {
		t.Fatalf("stops = %v, want exactly one", stops)
	}
	// The ref must be the one Boot handed back: 4000 is the fake's first boot
	// ref, so asserting the exact value is what can actually fail here.
	const wantRef sandbox.MachineRef = 4000
	if stops[0] != wantRef {
		t.Fatalf("stopped ref = %v, want the ref Boot returned (%v)", stops[0], wantRef)
	}
}

// TestCreateSandboxFailureReleasesTheMachineHandle pins the failure-path
// cleanup: a sandbox that ends Failed must not leave its booted machine handle
// resident in sandbox.Deps.Machines, or every failed create leaks one entry for the
// lifetime of the process — UNLESS the runtime refused to stop it, because then
// the VMM is still running and the handle is the only way to reach it.
func TestCreateSandboxFailureReleasesTheMachineHandle(t *testing.T) {
	tests := []struct {
		name      string
		arrange   func(*support)
		wantAlive bool
	}{
		{
			name:    "workload never became ready",
			arrange: func(h *support) { h.agent.FailReady(errors.New("agent never became ready")) },
		},
		{
			name: "runtime refused to stop",
			arrange: func(h *support) {
				h.runtime.FailStop(errors.New("vm refused to die"))
				h.agent.FailReady(errors.New("agent never became ready"))
			},
			// The VMM may still be writing the disk: dropping the handle would
			// lose the only thing that can stop it.
			wantAlive: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newSupport()
			tt.arrange(h)

			sb, err := h.creater().CreateSandbox(context.Background(), validCreateCommand())
			if err == nil {
				t.Fatal("expected a creation error")
			}
			if sb == nil || sb.State() != sandbox.StateFailed {
				t.Fatalf("sandbox = %+v, want a Failed aggregate", sb)
			}
			ref := sb.MachineRef()
			if ref == 0 {
				t.Fatal("sandbox carries no machine ref; it never booted")
			}
			_, getErr := h.deps().Machines.Get(ref)
			if !tt.wantAlive {
				if getErr == nil {
					t.Fatalf("machine %v is still resident in sandbox.Deps.Machines after a Failed create", ref)
				}
				return
			}
			if getErr != nil {
				t.Fatalf("machine %v dropped although the stop failed: %v", ref, getErr)
			}
			if !errors.Is(err, sandbox.ErrProcessSurvived) {
				t.Fatalf("err = %v, want sandbox.ErrProcessSurvived", err)
			}
			if got := h.artifacts.Discarded(); len(got) != 0 {
				t.Fatalf("Discard(%v): the disk of a possibly-live VMM was removed", got)
			}
		})
	}
}

func TestCreateSandboxCompensationContinuesAfterACompensationError(t *testing.T) {
	// A failing cleanup step must not abort the remaining cleanups: leaking
	// the netns because Stop failed is worse than a partial teardown. What it
	// DOES change is the disk: a VMM that would not stop may still be writing
	// it, so the writable is left for the startup sweep.
	h := newSupport()
	h.runtime.FailStop(errors.New("stop failed"))
	h.agent.FailReady(errors.New("nope"))

	_, err := h.creater().CreateSandbox(context.Background(), validCreateCommand())
	if err == nil {
		t.Fatal("expected an error")
	}
	want := []string{
		"artifact.Materialize",
		"artifact.Writable",
		"network.Attach",
		"runtime.Boot",
		"network.Carrier",
		"network.Egress",
		"agent.WaitReady",
		"runtime.Stop",
		"network.Detach",
		"artifact.Release",
	}
	if got := h.calls(); !reflect.DeepEqual(got, want) {
		t.Fatalf("call order:\n got %v\nwant %v", got, want)
	}
	if len(h.network.Detached()) != 1 {
		t.Fatal("netns was not detached after Stop failed")
	}
	if len(h.artifacts.Released()) != 1 {
		t.Fatal("artifact was not released after Stop failed")
	}
	if got := h.artifacts.Discarded(); len(got) != 0 {
		t.Fatalf("Discard(%v): a VMM that would not stop may still write the disk", got)
	}
	if !errors.Is(err, sandbox.ErrProcessSurvived) {
		t.Fatalf("err = %v, want sandbox.ErrProcessSurvived", err)
	}
}

func TestCreateSandboxHonoursExplicitID(t *testing.T) {
	h := newSupport()
	cmd := validCreateCommand()
	cmd.ID = "explicit-one"

	sb, err := h.creater().CreateSandbox(context.Background(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	if sb.ID() != "explicit-one" {
		t.Fatalf("id = %q, want explicit-one", sb.ID())
	}
}

func TestCreateSandboxAppliesDefaults(t *testing.T) {
	h := newSupport()
	cmd := sandbox.CreateCommand{Image: "alpine:3.20"}
	// A resolver is required (there is no default for it on purpose: a
	// hardcoded resolver is the defect this replaced), so the command carries
	// one while the fields under test keep their zero values.
	cmd.DNS = []string{"203.0.113.9"}
	sb, err := h.creater().CreateSandbox(context.Background(), cmd)
	if err != nil {
		t.Fatalf("sandbox.CreateSandbox with defaults: %v", err)
	}
	if sb.MemoryMiB() != sandbox.MemoryMiB(sandbox.MinMemoryMiB) {
		t.Fatalf("memory = %v, want the measured floor %d", sb.MemoryMiB(), sandbox.MinMemoryMiB)
	}
	if sb.VCPUs() != 1 {
		t.Fatalf("vcpus = %v, want 1", sb.VCPUs())
	}
	if sb.State() != sandbox.StateReady {
		t.Fatalf("state = %v, want Ready", sb.State())
	}
}

// TestConstructorsPanicOnInvalidDeps pins the documented contract of the three
// use-case constructors: a half-wired sandbox.Deps is rejected by panicking at wiring
// time, never by returning an error from the first command.
func TestConstructorsPanicOnInvalidDeps(t *testing.T) {
	broken := sandbox.Deps{} // every port nil, so validate() fails
	good := newSupport().deps()

	tests := []struct {
		name string
		// validate is the check the constructor under test runs; a case whose
		// wiring passes it proves nothing.
		validate func() error
		call     func()
		// want is the sentinel the constructor's panic must wrap. The command
		// verbs report their own sandbox.ErrMisconfigured, so a case that asserted the
		// lifecycle sentinel would be asserting the wrong package's rule.
		want error
	}{
		{
			name:     "sandbox.NewCreateSandbox",
			validate: broken.Validate,
			call:     func() { sandbox.NewCreateSandbox(broken) },
			want:     sandbox.ErrMisconfigured,
		},
		{
			name:     "sandbox.NewStopSandbox",
			validate: broken.Validate,
			call:     func() { sandbox.NewStopSandbox(broken, sandbox.NewRepo()) },
			want:     sandbox.ErrMisconfigured,
		},
		{
			// The command verbs take command.Deps, which EMBEDS sandbox.Deps and
			// adds Stream and Control. A nil Stream is therefore a refusal of the
			// command slice, not of the lifecycle one, and the assertion is that
			// the constructor still panics rather than failing at the first exec.
			name: "command.NewExecProcess",
			validate: func() error {
				return command.Deps{Deps: good}.Validate()
			},
			call: func() { command.NewExecProcess(command.Deps{Deps: good}, sandbox.NewRepo()) },
			want: command.ErrMisconfigured,
		},
		{
			name: "sandbox.NewCreateSandbox with only one port missing",
			validate: func() error {
				d := good
				d.Machines = nil
				return d.Validate()
			},
			call: func() {
				d := good
				d.Machines = nil
				sandbox.NewCreateSandbox(d)
			},
			want: sandbox.ErrMisconfigured,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.validate(); err == nil {
				t.Fatal("test setup: the sandbox.Deps passed validation, the case proves nothing")
			}
			func() {
				defer func() {
					got := recover()
					if got == nil {
						t.Fatal("constructor did not panic on an invalid sandbox.Deps")
					}
					err, ok := got.(error)
					if !ok || !errors.Is(err, tt.want) {
						t.Fatalf("panic value = %v, want an error wrapping %v", got, tt.want)
					}
				}()
				tt.call()
			}()
		})
	}
}
