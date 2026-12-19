package kata

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/types/known/emptypb"

	"aiboxd/internal/adapters/kata/protocols"
	agentgrpc "aiboxd/internal/adapters/kata/protocols/grpc"
	"aiboxd/internal/adapters/kata/transport"
	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// agentService is the ttrpc service name every kata-agent RPC is addressed to
// (agent_ttrpc.pb.go:58, srv.RegisterService("grpc.AgentService", ...)).
const agentService = "grpc.AgentService"

// defaultAgentVsockPort is the guest port kata-agent listens on
// (DEFAULT_AGENT_VSOCK_PORT; demo/agent-probe/main.go:19).
const defaultAgentVsockPort uint32 = 1024

// containerID is the id of the one real container this adapter creates per VM.
//
// Container identity: the pause and real
// containers are created once per VM, but ports.Command carries no container
// id, so a second Exec has nothing to name a different container with. One
// sandbox currently means exactly one container, and every Exec targets this
// one. Multi-container sandboxes need a container id on the command, which is a
// port change and is deliberately NOT made here.
const containerID = "ctr-1"

// readChunkBytes is the Len requested on every ReadStdout/ReadStderr call. The
// proven demo used 4096 (demo/agent-probe/main.go:441).
const readChunkBytes uint32 = 4096

// streamChunkBuffer is the capacity, in chunks, of each of an ExecStream's two
// channels.
//
// Buffered so the HTTP writer can be several flushes behind the guest without a
// read stalling: every stall is a stalled read, and a stalled read of one stream
// is time the guest pipes are not being drained.
//
// Bounded, and deliberately small, so a chatty command cannot allocate without
// limit while a slow consumer is not looking. The bound is in CHUNKS and each
// chunk is at most readChunkBytes, so the worst case per stream is
// streamChunkBuffer*readChunkBytes (16 KiB) whether the command writes one byte
// or a gigabyte.
//
// When the consumer is slower than the producer the reader BLOCKS on the send
// rather than growing a queue or dropping output: guest output cannot be
// reconstructed once discarded, so backpressure into the guest is the only
// correct answer. The cost is that a completely stopped consumer eventually stops
// the read, which is why Close exists.
const streamChunkBuffer = 4

// Agent is the kata-agent implementation of ports.Agent.
//
// It holds no connection and no global state: every port method dials the
// machine's vsock socket, performs the Firecracker handshake, makes its calls
// and closes. The reason is failure ownership — a cached client would have to be
// invalidated whenever a VM died, and nothing in this adapter is told that a VM
// died, so a cached client could only ever be a stale handle pointed at a
// recycled socket path. A per-call connection cannot go stale.
//
// The trade, stated plainly: one dial plus one CONNECT/OK handshake per port
// call. ttrpc multiplexes every stream over one connection, so sharing a
// connection would not make the calls themselves faster — only the dial. That
// cost is paid deliberately and is bounded by the caller's context.
type Agent struct {
	guestPort uint32
	// execSeq names each execution. It is per-adapter state only, not shared
	// globally, and it exists because the exec id is the guest-side key of the
	// process map: reusing one would be refused as "process already exists".
	execSeq atomic.Uint64

	// WaitBudget bounds how long WaitReady keeps retrying for an agent that is
	// not yet answering. Zero means defaultWaitReadyBudget.
	//
	// It is exported because it is a DEPLOYMENT value, not an implementation
	// detail: how long boot may take before a create is failed is the
	// operator's call, and the demo's own bound (10s) is only the default.
	//
	// Provision does not read it — provisioning is not idempotent and must fail
	// fast (Provision's doc).
	WaitBudget time.Duration

	// dialFn is the dial seam. Nil means transport.NewVsock.
	//
	// It exists for one reason: without it, the property that THIS FIX is about
	// — "a transient refusal is retried, and a success on attempt N is a
	// success" — could only be asserted by booting a VM and hoping the agent is
	// slow, which is exactly the experiment that produced the bug. With it, the
	// refusal sequence is data and the assertion is exact.
	//
	// Production leaves it nil. Do not delete it as "unnecessary indirection":
	// the alternative is a test that sleeps for a real budget and races a real
	// guest.
	dialFn func(context.Context, ports.Machine) (*transport.Client, error)

	// clock supplies the waits between attempts and the elapsed-time
	// accounting. Nil means realClock.
	//
	// It is a seam for the same reason dialFn is: a backoff sequence and a
	// budget expiry are asserted as VALUES (recorded delays, a virtual clock),
	// so no test spends ten seconds proving that ten seconds pass.
	clock clock
}

// defaultWaitReadyBudget bounds WaitReady when WaitBudget is zero.
//
// It comes from the demo, not from a guess: demo/jailer-net/run.sh waits
// 10s (seq 1 100 × sleep 0.1, run.sh:654-657) for the vsock socket to appear
// before it dies, and then waits again before probing. The demo also measured
// 2-3s boot-to-target. 10s is therefore the bound the proven run used for the
// guest to become ready, and the observed failure — a refusal at 0.33s of guest
// uptime — fits inside it with room to spare.
const defaultWaitReadyBudget = 10 * time.Second

// waitReadyInitialBackoff and waitReadyMaxBackoff are the backoff ends.
//
// The first attempt is immediate, so these bound the sleeps BETWEEN attempts.
// 50ms is short because a healthy agent answers soon after init and the cost of
// an extra attempt is one socket dial; 250ms is the cap because an uncapped
// doubling sleep would make the last wait of a multi-second budget seconds long
// and push the next dial out well past the moment the agent became ready.
const (
	waitReadyInitialBackoff = 50 * time.Millisecond
	waitReadyMaxBackoff     = 250 * time.Millisecond
)

// clock is the two operations WaitReady needs from time: wait, and account for
// the time already spent. Both are injected so tests never sleep a real budget.
type clock interface {
	// sleep waits for d or until ctx is done, whichever comes first.
	sleep(d time.Duration)
	// since reports the elapsed time from start.
	since(start time.Time) time.Duration
}

// realClock is the production clock.
//
// It carries no context: the caller selects on ctx's Done alongside the wait, so
// a cancellation is observed even when the sleep is real. That is why the
// interface takes no context — a clock that had to know about cancellation
// would need a fake one in every test that only wants the delays.
type realClock struct{}

func (realClock) sleep(d time.Duration) {
	if d > 0 {
		time.Sleep(d)
	}
}

func (realClock) since(start time.Time) time.Duration { return time.Since(start) }

// nextExecSeq returns the next execution id number for this adapter.
func (a *Agent) nextExecSeq() uint64 { return a.execSeq.Add(1) }

// NewAgent returns an adapter that talks to kata-agent on guestPort. A zero
// port means the agent's default, 1024.
func NewAgent(guestPort uint32) *Agent {
	if guestPort == 0 {
		guestPort = defaultAgentVsockPort
	}
	return &Agent{guestPort: guestPort}
}

var _ ports.Agent = (*Agent)(nil)

// WaitReady blocks until the guest's agent answers, retrying until the budget
// expires.
//
// It is the one verb whose contract is "wait", and it used to perform exactly
// one dial and one Check — it did not wait, it probed. The first real microVM
// proved what that costs: the guest was healthy (vda/vdb enumerated, TUN/TAP up,
// vsock device notified, PF_VSOCK registered) and the client still failed with
//
//	kata transport: vsock handshake failed: muxer closed the connection without
//	replying for guest port 1024
//
// while the guest's kernel log was at 0.33s. kata-agent binds after init, which
// the demo measured at 2-3s; the demo itself waits 10s for the vsock socket
// (run.sh:654-657). The refusal was a transient, and nothing retried it.
//
// EVERY ATTEMPT IS RETRIED WHOLE — dial, CONNECT/OK handshake, grpc.Health
// Check — because each is the part that can be transient and they fail in
// different places:
//
//   - the muxer socket may not exist yet (dial: ENOENT),
//   - the socket may exist with no guest listener behind it (the muxer closes
//     without replying: transport.ErrHandshake / errNoReply),
//   - the agent may accept the connection before grpc.Health serves.
//
// Retrying only the dial would miss the third; retrying only the Check would
// miss the first two.
//
// READINESS is still, and only, a served health reply. The console log is not
// the gate: it is a printk stream, its readiness line is not a protocol, and it
// can appear before the listener binds (demo/agent-probe/main.go:54-73 — the
// demo's M1/M2). The health check is issued directly rather than through a
// generated stub because the transport takes service and method by name;
// "grpc.Health"/"Check" are the names the demo used.
//
// BOUNDED BY BOTH the budget and the caller's ctx, whichever comes first. A
// caller with a shorter deadline keeps its own bound, and its error —
// context.Canceled or context.DeadlineExceeded — is returned verbatim rather
// than the last dial failure: "the caller gave up" and "the guest refused" are
// different facts and must not print the same string.
//
// ON EXPIRY the error states the budget it waited, the number of attempts and
// the last underlying failure, so an operator can tell "the agent never came up"
// (budget exhausted, always refused) from "the agent came up late" (succeeded)
// without reproducing the run.
//
// It checks health and nothing else. It must NOT provision: creating the
// sandbox and its containers is Provision's job, and provisioning is not
// idempotent — a second sequence re-sends container creation the guest rejects
// for duplicate ids. Keeping the two verbs apart is what lets WaitReady retry.
func (a *Agent) WaitReady(ctx context.Context, m ports.Machine) error {
	if ctx == nil {
		ctx = context.Background()
	}
	budget := a.WaitBudget
	if budget <= 0 {
		budget = defaultWaitReadyBudget
	}
	clk := a.readClock()

	start := time.Now()
	attempts := 0
	var lastErr error
	delay := waitReadyInitialBackoff

	for {
		// The caller's ctx is checked BEFORE every attempt and before every
		// sleep, so a cancellation between two attempts cannot buy one more
		// dial or one more sleep.
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wait ready for machine %d: %w", m.Ref(), err)
		}

		attempts++
		err := a.attemptReady(ctx, m)
		if err == nil {
			return nil
		}
		lastErr = err

		// A cancelled/expired context during the attempt is the caller's
		// bound, not a guest refusal: report it as such, immediately.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("wait ready for machine %d: %w", m.Ref(), ctxErr)
		}

		elapsed := clk.since(start)
		if elapsed >= budget {
			return fmt.Errorf("wait ready for machine %d: agent did not answer within %v (%d attempts): %w",
				m.Ref(), elapsed, attempts, lastErr)
		}

		// Do not oversleep the budget: the last wait ends when it expires.
		if remaining := budget - elapsed; delay > remaining {
			delay = remaining
		}
		clk.sleep(delay)

		// Grow to the cap. Doubling from 50ms reaches 250ms in three sleeps,
		// so a 10s budget costs a bounded number of dials rather than
		// hundreds.
		if delay < waitReadyMaxBackoff {
			delay *= 2
			if delay > waitReadyMaxBackoff {
				delay = waitReadyMaxBackoff
			}
		}
	}
}

// attemptReady performs one complete readiness attempt: dial, handshake (inside
// NewVsock) and grpc.Health Check. The connection is closed here, on every path,
// so a retry loop cannot leak one socket per refusal.
func (a *Agent) attemptReady(ctx context.Context, m ports.Machine) error {
	c, err := a.dial(ctx, m)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()

	var resp agentgrpc.HealthCheckResponse
	return c.Call(ctx, "grpc.Health", "Check", &agentgrpc.CheckRequest{}, &resp)
}

// readClock returns the clock to use: the injected one when set, the real one
// otherwise.
func (a *Agent) readClock() clock {
	if a.clock != nil {
		return a.clock
	}
	return realClock{}
}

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
// It is NOT idempotent (ports.Agent.Provision): the caller calls it once per
// machine, after WaitReady.
//
// A GuestSpec with no resolvers is REFUSED (CreateSandboxChecked), and the
// refusal is the LAST hop of the same rule the app applies before anything
// boots: a guest with an empty resolv.conf comes up Ready and then fails every
// name lookup with "bad address", which reads as a network fault. The payload
// builder owns the refusal so no adapter can send the DNS-less request.
func (a *Agent) Provision(ctx context.Context, m ports.Machine, spec ports.GuestSpec) error {
	req, err := CreateSandboxChecked(spec.SandboxID, spec.Hostname, spec.DNS)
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
// not idempotent and the caller owns calling each once (ports.Agent).
func (a *Agent) Resume(ctx context.Context, m ports.Machine, spec ports.GuestSpec) error {
	req, err := CreateSandboxChecked(spec.SandboxID, spec.Hostname, spec.DNS)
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
func imageContainer(spec ports.GuestSpec) func(sandboxID, containerID string, att domain.Attachment) (*agentgrpc.CreateContainerRequest, error) {
	return func(sandboxID, containerID string, att domain.Attachment) (*agentgrpc.CreateContainerRequest, error) {
		return CreateContainerFromImage(sandboxID, containerID, att, spec.ImageConfig,
			specRequest{GIDPolicy: spec.GIDPolicy})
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
func provisionOn(ctx context.Context, c *transport.Client, req *agentgrpc.CreateSandboxRequest, att domain.Attachment,
	realContainer func(sandboxID, containerID string, att domain.Attachment) (*agentgrpc.CreateContainerRequest, error)) error {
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
	if err := c.Call(ctx, agentService, "UpdateInterface", UpdateInterface(att), &protocols.Interface{}); err != nil {
		return fmt.Errorf("update interface for sandbox %q: %w", sandboxID, err)
	}
	routes, err := UpdateRoutes(att)
	if err != nil {
		return fmt.Errorf("update routes for sandbox %q: %w", sandboxID, err)
	}
	if err := c.Call(ctx, agentService, "UpdateRoutes", routes, &agentgrpc.Routes{}); err != nil {
		return fmt.Errorf("update routes for sandbox %q: %w", sandboxID, err)
	}

	// Pause container first: it creates the pid namespace the real container
	// joins. Start is a separate RPC from Create; an unstarted pause container
	// registers nothing, so both are sequenced before the real container.
	pause := PauseContainer(sandboxID)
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

// Exec runs cmd inside the sandbox's one container and returns its output and
// exit code.
//
// Sequence, per the demo (demo/agent-probe/main.go:150-172): ExecProcess, read
// both streams to EOF, then WaitProcess. Waiting last is not cosmetic: a guest
// process that is still running has not finished writing, so a Wait first would
// race the output.
//
// A non-zero exit code is a RESULT, not an error (ports.Agent): only a failure
// of the channel is returned as an error.
func (a *Agent) Exec(ctx context.Context, m ports.Machine, cmd ports.Command) (ports.ExecResult, error) {
	c, err := a.dial(ctx, m)
	if err != nil {
		return ports.ExecResult{}, fmt.Errorf("exec on machine %d: %w", m.Ref(), err)
	}
	defer func() { _ = c.Close() }()

	// The exec id is the key of the agent's process map, so it must name THIS
	// execution: a fixed value would make every Exec after the first fail with
	// "process already exists". A per-adapter atomic counter keeps it unique
	// for the life of the process, which is longer than any guest process this
	// adapter starts.
	execID := fmt.Sprintf("exec-%d", a.nextExecSeq())

	req := ExecProcess("", containerID, execID, cmd)
	if cmd.Dir != "" && req.GetProcess() != nil {
		req.Process.Cwd = cmd.Dir
	}

	var accepted emptypb.Empty
	if err := c.Call(ctx, agentService, "ExecProcess", req, &accepted); err != nil {
		return ports.ExecResult{}, fmt.Errorf("exec %q in machine %d: %w", cmd.Path, m.Ref(), err)
	}

	stdout, stderr, err := readBoth(ctx, c, containerID, execID)
	if err != nil {
		return ports.ExecResult{}, fmt.Errorf("exec %q in machine %d: %w", cmd.Path, m.Ref(), err)
	}

	var waited agentgrpc.WaitProcessResponse
	if err := c.Call(ctx, agentService, "WaitProcess",
		&agentgrpc.WaitProcessRequest{ContainerId: containerID, ExecId: execID}, &waited); err != nil {
		return ports.ExecResult{}, fmt.Errorf("exec %q in machine %d: wait: %w", cmd.Path, m.Ref(), err)
	}

	return ports.ExecResult{
		// Exit code passes through untransformed. See the doc comment on
		// waitProcessStatus for why, and read it before adding anything here.
		ExitCode: waitProcessStatus(waited.GetStatus()),
		Stdout:   stdout,
		Stderr:   stderr,
	}, nil
}

// syncScript is what Sync runs. `/bin/sh -c sync` rather than `/bin/sync`
// because every kata guest root filesystem has a shell while a busybox image may
// ship no standalone `sync` binary; running it through the container's own
// init environment is the same thing `umount` does before it detaches a drive.
const syncScript = "sync"

// Sync flushes the guest's filesystem to the writable disk.
//
// It is one ExecProcess of `/bin/sh -c "sync"` in the sandbox's one container,
// then both streams drained to EOF and WaitProcess: sync(1) returns after the
// kernel's writeback completed, so the flush is only finished when the process
// EXITED. Waiting is not optional — a kill of the VMM that races a still-running
// sync loses exactly the page-cache writes the call exists to land.
//
// A non-zero exit is an ERROR, unlike Exec: the caller's next step is to stop and
// preserve the disk, and "flush failed" must not be reported as "the disk is
// clean". The transport's own failures are errors for the same reason.
//
// ctx bounds the whole call (dial, exec, reads, wait), and it must not kill or
// reset the VM: a cancelled Sync leaves the guest to finish the writeback on its
// own; ports.Agent.Sync owns that contract.
func (a *Agent) Sync(ctx context.Context, m ports.Machine) error {
	c, err := a.dial(ctx, m)
	if err != nil {
		return fmt.Errorf("sync machine %d: %w", m.Ref(), err)
	}
	defer func() { _ = c.Close() }()

	execID := fmt.Sprintf("sync-%d", a.nextExecSeq())
	req := ExecProcess("", containerID, execID,
		ports.Command{Path: "/bin/sh", Args: []string{"-c", syncScript}})

	var accepted emptypb.Empty
	if err := c.Call(ctx, agentService, "ExecProcess", req, &accepted); err != nil {
		return fmt.Errorf("sync machine %d: %w", m.Ref(), err)
	}

	// Draining before waiting is the same ordering Exec needs: an unread pipe
	// can fill and block sync, and WaitProcess has nothing to wait for until it
	// exits.
	if _, _, err := readBoth(ctx, c, containerID, execID); err != nil {
		return fmt.Errorf("sync machine %d: %w", m.Ref(), err)
	}

	var waited agentgrpc.WaitProcessResponse
	if err := c.Call(ctx, agentService, "WaitProcess",
		&agentgrpc.WaitProcessRequest{ContainerId: containerID, ExecId: execID}, &waited); err != nil {
		return fmt.Errorf("sync machine %d: wait: %w", m.Ref(), err)
	}
	if code := waitProcessStatus(waited.GetStatus()); code != 0 {
		return fmt.Errorf("sync machine %d: sync exited %d", m.Ref(), code)
	}
	return nil
}

// waitProcessStatus converts WaitProcessResponse.Status to a domain exit code.
//
// It is the identity on purpose, and it must stay that way.
//
// kata-containers 4.4.0 src/agent/src/rpc.rs:706 sets
//
//	resp.status = p.exit_code
//
// and src/agent/src/signal.rs:36-37 fills p.exit_code from
// WaitStatus::Exited(_, code) => code and WaitStatus::Signaled(_, sig, _) =>
// 128 + sig. The wire value is therefore the exit code itself: exit 1 arrives as
// 1, and a SIGKILL death as 137.
//
// A `>>8` (the classic decode of a RAW wait status word) turns 1 into 0 and 137
// into 0 — every failure would be reported as success. There is no
// "256 problem" to fix, and no masking of any kind happens here. The test
// TestAgentExitStatusIsTheExitCodeNotARawWaitStatus exists to catch exactly that
// edit.
func waitProcessStatus(status int32) domain.ExitCode {
	return domain.ExitCode(status)
}

// commandArgs builds argv for ExecProcess: argv[0] is the binary itself, so the
// path must lead rather than be dropped.
func commandArgs(cmd ports.Command) []string {
	args := make([]string, 0, len(cmd.Args)+1)
	args = append(args, cmd.Path)
	return append(args, cmd.Args...)
}

// readBoth drains stdout and stderr to EOF concurrently and returns the bytes
// each stream produced.
//
// Concurrency is required, not an optimisation: ReadStdout and ReadStderr each
// BLOCK inside the agent until data is available or the process exits
// (rpc.rs:817-895). Run sequentially, a blocking stdout read would starve
// stderr, and a process writing enough stderr to fill that pipe would deadlock
// against a reader that is still waiting on stdout.
//
// A failure from either stream is returned, joined, so neither failure is lost;
// the peer goroutine's context is cancelled by the same ctx that bounds the
// call, so it cannot outlive the caller.
func readBoth(ctx context.Context, c *transport.Client, ctrID, execID string) (stdout, stderr []byte, err error) {
	var wg sync.WaitGroup
	var (
		outBytes, errBytes []byte
		outErr, errErr     error
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		outBytes, outErr = readUntilEmpty(ctx, c, "ReadStdout", ctrID, execID)
	}()
	go func() {
		defer wg.Done()
		errBytes, errErr = readUntilEmpty(ctx, c, "ReadStderr", ctrID, execID)
	}()
	wg.Wait()

	if err := errorsJoin(outErr, errErr); err != nil {
		return nil, nil, err
	}
	return outBytes, errBytes, nil
}

// readStreamChunks reads one stream until the agent answers with an EMPTY
// response, handing each non-empty chunk to emit.
//
// It is the shared loop behind both output paths: readUntilEmpty accumulates the
// chunks into one buffer for Exec, and the streaming path forwards them as they
// arrive. The EOF rule therefore cannot drift between the two — an edit here
// changes both, which is the point of extracting it.
//
// kata-containers 4.4.0 src/agent/src/rpc.rs:817-895: the agent reads a
// nonblocking pipe inside a `select!` against an exit notifier, so a read with no
// data buffered BLOCKS rather than returning empty, and an empty response appears
// only at process exit, after a 500 ms drain. An empty response is EOF and
// nothing else.
//
// The reader MUST stop on the FIRST empty response. It must not poll, sleep and
// retry, and must not use WaitProcess as the terminator: a retrying reader would
// truncate or duplicate output and turn a clean EOF into an unbounded loop.
// TestAgentReadsUntilAnEmptyResponse and TestStreamReaderStopsOnTheFirstEmptyResponse
// pin the stop.
//
// emit receives the guest's slice as returned. Emitters that retain it past the
// call must copy; the protobuf response is not reused here, so this is a
// property of the caller, not of the loop.
func readStreamChunks(ctx context.Context, c *transport.Client, method, ctrID, execID string, emit func([]byte) error) error {
	for {
		var resp agentgrpc.ReadStreamResponse
		req := &agentgrpc.ReadStreamRequest{ContainerId: ctrID, ExecId: execID, Len: readChunkBytes}
		if err := c.Call(ctx, agentService, method, req, &resp); err != nil {
			return fmt.Errorf("%s: %w", method, err)
		}
		data := resp.GetData()
		if len(data) == 0 {
			// EOF. Stop here — see the doc comment above.
			return nil
		}
		if err := emit(data); err != nil {
			return err
		}
	}
}

// readUntilEmpty reads one stream to EOF and returns everything it produced.
func readUntilEmpty(ctx context.Context, c *transport.Client, method, ctrID, execID string) ([]byte, error) {
	var out []byte
	err := readStreamChunks(ctx, c, method, ctrID, execID, func(chunk []byte) error {
		out = append(out, chunk...)
		return nil
	})
	return out, err
}

// errorsJoin returns the first non-nil error, or nil when both are nil, and
// keeps both messages so neither stream's failure is hidden.
func errorsJoin(a, b error) error {
	switch {
	case a != nil && b != nil:
		return fmt.Errorf("%w; %w", a, b)
	case a != nil:
		return a
	default:
		return b
	}
}

// dial opens a fresh connection to m's agent, performing the muxer handshake.
//
// Called once per port method and closed by that method. The results are the
// transport's named errors: ErrDial when the socket cannot be reached,
// ErrHandshake when the muxer refused, so a caller can tell "the VM is not up
// yet" from "the guest agent refused" without parsing a message.
//
// The seam is consulted first: nil means the real transport. Provision, Exec and
// the streamer all go through here too, which is why it is the ONE place a test
// substitutes a dial.
func (a *Agent) dial(ctx context.Context, m ports.Machine) (*transport.Client, error) {
	if m == nil {
		return nil, fmt.Errorf("%w: no machine", transport.ErrDial)
	}
	if a.dialFn != nil {
		return a.dialFn(ctx, m)
	}
	return transport.NewVsock(ctx, m.VsockPath(), a.guestPort)
}
