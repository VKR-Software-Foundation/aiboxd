package tests

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"aiboxd/internal/adapters/inbound/cli/options"
	svdeps "aiboxd/internal/adapters/inbound/cli/sandboxverbs/deps"
	svverbs "aiboxd/internal/adapters/inbound/cli/sandboxverbs/verbs"
	cmdp "aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// --- 4. the guest's exit code survives exec -------------------------------
// TestSandboxExecPropagatesTheGuestExitCode is requirement 4, and the
// resolution of the collision the brief names: ONE exec in a process, so the
// guest's exit code IS the process's exit code.
//
// MUTATION: return 0 always -> red on every non-zero case below. Map a guest code
// that lands ON 1 or 2 to a different number -> red, because the documented
// truth is that the guest's code is passed through unchanged.
func TestSandboxExecPropagatesTheGuestExitCode(t *testing.T) {
	for _, guest := range []kernel.ExitCode{0, 1, 2, 7, 42, 255} {
		t.Run(fmt.Sprint(int(guest)), func(t *testing.T) {
			deps, sb := seededSandbox(t)
			// The fake STREAMER answers, not the agent: exec now drives the
			// streaming use case (cmdp.RunCommand), so the scripted chunks and exit
			// code are what the verb must forward and pass through. The fake does
			// not interpret `exit 7` — the code below is the adapter's report. The
			// stderr chunk is scripted through the test's own decorator, because the
			// fake's stderr channel is empty by design.
			streamer := scriptableStreamer(t, deps)
			streamer.SetChunks([]byte("to stdout\n"))
			streamer.SetExitCode(guest)
			prevStream := svdeps.GroupStream
			svdeps.GroupStream = func(string, *sandbox.Deps) cmdp.ExecStreamer {
				return &interleavingStreamer{
					ExecStreamer: streamer,
					stderr:       []timedChunk{{data: []byte("to stderr\n")}},
				}
			}
			t.Cleanup(func() { svdeps.GroupStream = prevStream })

			code, stdout, stderr := runSandbox(t, "sandbox", "exec", sb.ID(), "--", "/bin/sh", "-c", "true")
			if code != int(guest) {
				t.Fatalf("exec of a guest that exited %d made the CLI exit %d", guest, code)
			}
			if stdout != "to stdout\n" {
				t.Errorf("the guest's stdout did not reach the CLI's stdout: %q", stdout)
			}
			if stderr != "to stderr\n" {
				t.Errorf("the guest's stderr did not reach the CLI's stderr: %q", stderr)
			}
		})
	}
}

// TestSandboxExecStreamsBeforeItReturns is S3's first claim: exec forwards the
// guest's output AS IT ARRIVES, not once the command has finished.
//
// The delay is what makes the claim observable. The fake delivers its first chunk
// after chunkDelay from Start; the verb must have WRITTEN that chunk before the
// verb returns, because Wait happens after the drain. If the verb buffered — the
// previous implementation called NewExecProcess and wrote []byte at exit — the
// single Write would land at the END of the call, after both delays, so the
// elapsed time at the first write would be at least two delays and the write count
// would be 1.
//
// MUTATION: revert svverbs.RunExec to cmdp.NewExecProcess and write res.Stdout once
// -> red on both the write count (1, not 2) and the first-write timing. Collect the
// chunks and write them after Wait returns -> red on the timing, which is the whole
// point: bytes that exist are not bytes that streamed.
func TestSandboxExecStreamsBeforeItReturns(t *testing.T) {
	deps, sb := seededSandbox(t)
	streamer := scriptableStreamer(t, deps)
	const delay = 40 * time.Millisecond
	streamer.SetChunks([]byte("first\n"), []byte("second\n"))
	streamer.SetChunkDelay(delay)

	start := time.Now()
	out := newTimedWriter(start)
	errb := newTimedWriter(start)

	inv, err := sandboxInvocationFor(t, "exec", []string{sb.ID(), "--", "/bin/sh", "-c", "true"})
	if err != nil {
		t.Fatalf("build invocation: %v", err)
	}
	inv.Stdout, inv.Stderr = out, errb
	code, runErr := svverbs.RunExec(t.Context(), inv)
	elapsed := time.Since(start)
	if runErr != nil {
		t.Fatalf("exec: %v", runErr)
	}
	if code != options.ExitOK {
		t.Fatalf("exec exited %d, want %d", code, options.ExitOK)
	}

	if got := out.all(); got != "first\nsecond\n" {
		t.Fatalf("the guest's stdout reached the CLI as %q, want %q", got, "first\nsecond\n")
	}
	if n := out.count(); n < 2 {
		t.Errorf("the guest's two chunks arrived as %d write(s): the verb buffered the stream "+
			"instead of forwarding each chunk as it arrived", n)
	}
	out.mu.Lock()
	first := out.writes[0].after
	second := out.writes[len(out.writes)-1].after
	out.mu.Unlock()
	// The gap between the two writes is the second signal, and the stronger one: a
	// buffered writer wrote both in one instant, so its gap is ~0 and its two writes
	// happen at ~2*delay.
	if gap := second - first; gap < delay/2 {
		t.Errorf("the two chunks were written %v apart after a %v call: they arrived "+
			"together, so the verb collected them instead of forwarding each one",
			gap, elapsed)
	}
	if first >= delay+delay/2 {
		t.Errorf("the first chunk was written %v into a %v call, so it did not arrive "+
			"before the verb returned: the output was buffered until the command exited",
			first, elapsed)
	}
}

// TestSandboxExecDoesNotReorderTheStreams is S3's correctness item.
//
// The old body called the BUFFERED ExecProcess and then wrote res.Stdout before
// res.Stderr, which serialises the two streams: a guest that writes "e" to stderr
// and then "o" to stdout came out as "o" then "e". This test scripts a stdout
// chunk, then a stderr chunk, then a final stdout chunk, and asserts exactly that
// order.
//
// WHAT IS ASSERTED, and nothing more: the cmdp.ExecStream carries TWO channels
// (internal/domain/command/ports/exec_stream.go:56-67), not one ordered channel, so a consumer can
// preserve each stream's own order and the order chunks were HANDED to it across
// the two channels — nothing stronger. The chunks are separated by a delay and the
// stderr one is injected between them, so each is alone on its channel when the
// verb selects; that is what makes this expected order a fact about the port
// rather than a guess about the adapter's scheduling.
//
// MUTATION: write all of stdout and only then all of stderr (the buffered body, or
// a streaming body that collects and re-emits per stream) -> red on the order
// "o1\n" then "e\n". Drain one channel to completion before touching the other ->
// red, because the second channel's chunk would come last.
func TestSandboxExecDoesNotReorderTheStreams(t *testing.T) {
	if testing.Short() {
		t.Skip("ordering assertion depends on the scripted delay between chunks")
	}
	deps, sb := seededSandbox(t)

	const delay = 40 * time.Millisecond
	// The guest's transcript: o1 to stdout, e to stderr, o2 to stdout, each one
	// delay apart. A test-local actor delivers them through the real
	// cmdp.ExecStream seam, so the verb reads an ordinary stream.
	inner := scriptableStreamer(t, deps)
	inner.SetChunks([]byte("o1\n"), []byte("o2\n"))
	inner.SetChunkDelay(delay)
	prevStream := svdeps.GroupStream
	svdeps.GroupStream = func(string, *sandbox.Deps) cmdp.ExecStreamer {
		return &interleavingStreamer{
			ExecStreamer: inner,
			stderr:       []timedChunk{{after: delay + delay/2, data: []byte("e\n")}},
		}
	}
	t.Cleanup(func() { svdeps.GroupStream = prevStream })

	start := time.Now()
	out := newTimedWriter(start)
	errb := newTimedWriter(start)

	inv, err := sandboxInvocationFor(t, "exec", []string{sb.ID(), "--", "/bin/sh", "-c", "true"})
	if err != nil {
		t.Fatalf("build invocation: %v", err)
	}
	inv.Stdout, inv.Stderr = out, errb

	code, runErr := svverbs.RunExec(t.Context(), inv)
	if runErr != nil {
		t.Fatalf("exec: %v", runErr)
	}
	if code != options.ExitOK {
		t.Fatalf("exec exited %d, want %d", code, options.ExitOK)
	}

	// The order the writer saw, across BOTH streams, reconstructed from the
	// write timestamps: that is the only observation a two-channel port allows.
	timeline := mergeTimeline(out, errb)
	want := []string{"o1\n", "e\n", "o2\n"}
	if len(timeline) != len(want) {
		t.Fatalf("the writer saw %d chunk(s) %q, want the guest's %d in arrival order %q",
			len(timeline), timeline, len(want), want)
	}
	for i := range want {
		if timeline[i] != want[i] {
			t.Fatalf("the guest's chunks arrived as %q, want %q: the two streams were "+
				"serialised, so arrival order is lost", timeline, want)
		}
	}
}

// TestSandboxExecRequiresTheCommandAfterADoubleDash: the guest argv is what
// follows `--`. A missing name and a missing `--` are both usage errors, because
// guessing which token was the sandbox and which the program is the ambiguity
// the separator exists to remove.
//
// THE SEPARATOR CASE IS MADE UNAMBIGUOUS TWO WAYS, because on this host the
// naive version proved nothing: with no fixture installed, `exec sb-1 /bin/true`
// reached the resolver and exited 1 on the host's systemd-resolved stub, so the
// "exit 2" assertion was satisfied by whatever failed first.
//
//  1. -dns is passed valid, so nothing but the separator check can refuse.
//  2. The assertion is the separator's own sentence, not the substring "--" —
//     which the usage line "exec NAME -- CMD [ARG...]" contains even when the
//     separator was never required.
//
// MUTATION: accept a bare `exec <name> /bin/true` -> red here (the command
// runs and exits 0 or the guest's code), and red for real, because a guest
// argument starting with "-" would be parsed as one of the CLI's own flags.
func TestSandboxExecRequiresTheCommandAfterADoubleDash(t *testing.T) {
	for name, args := range map[string]struct {
		argv []string
		want string
	}{
		"no separator": {[]string{"sandbox", "exec", "-dns=192.0.2.53", "sb-1", "/bin/true"},
			"needs -- before the command"},
		"no command": {[]string{"sandbox", "exec", "-dns=192.0.2.53", "sb-1", "--"},
			"needs a command after --"},
		"no sandbox": {[]string{"sandbox", "exec", "-dns=192.0.2.53"},
			"aiboxd sandbox exec NAME -- CMD"},
	} {
		t.Run(name, func(t *testing.T) {
			code, _, stderr := runSandbox(t, args.argv...)
			if code != options.ExitUsage {
				t.Fatalf("%v exited %d, want %d (usage): %q", args.argv, code, options.ExitUsage, stderr)
			}
			if !strings.Contains(stderr, args.want) {
				t.Errorf("the refusal does not carry %q, so it is not this check refusing: %q",
					args.want, stderr)
			}
		})
	}
}

// --- 7. the demo's invariants, on the new path ----------------------------

// TestSandboxExecRefusesAfterStop is the invariant the OLD demo proved (a
// refused exec after stop is a typed error, not a panic and not a success),
// asserted against the NEW code path: the exec verb, on a sandbox the stop verb
// stopped.
//
// THE SENTINEL IS sandbox.ErrSandboxStopped, not sandbox.ErrNotReady. exec drives the
// streaming use case (cmdp.RunCommand), which maps a STOPPED sandbox to its own
// sentinel before the readiness check — the HTTP layer renders it as 409
// sandbox_stopped (domain/command/usecase/run_command.go:56-61). The claim is unchanged: a stopped
// sandbox refuses the command and nothing of the guest's output is written.
//
// MUTATION: drop the use case's readiness gate and run the guest anyway -> red,
// because the fake streamer would answer exit 0.
func TestSandboxExecRefusesAfterStop(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	sb := createInRepo(t, deps, repo)
	if err := sandbox.NewStopSandbox(*deps, repo).StopSandbox(t.Context(), sb.ID()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	code, stdout, stderr := runSandbox(t, "sandbox", "exec", sb.ID(), "--", "/bin/true")
	if code != options.ExitFail {
		t.Fatalf("exec after stop exited %d, want %d: a stopped sandbox must not exec "+
			"(stdout %q stderr %q)", code, options.ExitFail, stdout, stderr)
	}
	if !strings.Contains(stderr, sandbox.ErrSandboxStopped.Error()) {
		t.Errorf("the refusal does not carry %v: %q", sandbox.ErrSandboxStopped, stderr)
	}
	if stdout != "" {
		t.Errorf("a refused exec wrote the guest's stdout anyway: %q", stdout)
	}
}
