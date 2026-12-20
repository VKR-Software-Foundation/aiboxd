package guest

import (
	"aiboxd/internal/command"
	"aiboxd/internal/runtime/kata/transport"
	"aiboxd/internal/sandbox/ports"
	"context"
	"fmt"
	"sync/atomic"
	"time"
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
// containers are created once per VM, but command.Command carries no container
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

// Agent is the kata-agent implementation of command.Agent.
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

// The agent satisfies BOTH halves of the split port. It is ONE adapter: the
// lifecycle verbs and Exec share this connection's behaviour, and the split only
// decides which interface a consuming slice may name.
var (
	_ ports.GuestAgent  = (*Agent)(nil)
	_ command.ExecAgent = (*Agent)(nil)
)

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
