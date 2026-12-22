package tests

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"aiboxd/internal/adapters/inbound/cli/options"
	root "aiboxd/internal/adapters/inbound/cli/sandboxverbs"
	svdeps "aiboxd/internal/adapters/inbound/cli/sandboxverbs/deps"
	svinvoke "aiboxd/internal/adapters/inbound/cli/sandboxverbs/invoke"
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
				return &stderrStreamer{
					ExecStreamer: streamer,
					stderr:       [][]byte{[]byte("to stderr\n")},
				}
			}
			t.Cleanup(func() { svdeps.GroupStream = prevStream })

			code, stdout, stderr := runSandbox(t, "sandbox-dev", "exec", sb.ID(), "--", "/bin/sh", "-c", "true")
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
// The claim is observed through gates, not a clock: the scripted stream delivers
// "first\n" and then waits until the CLI's writer has actually received that
// write before it produces "second\n". A verb that buffered until the stream
// ended would never write "first\n" before the stream tried to finish, so the
// script records a failure flag and the test fails on that fact rather than on
// elapsed time.
//
// MUTATION: revert svverbs.RunExec to cmdp.NewExecProcess and write res.Stdout once
// -> red on the write count (1, not 2) and on the gate ordering. Collect the
// chunks and write them after Wait returns -> red on the gate ordering, which is
// the whole point: bytes that exist are not bytes that streamed.
func TestSandboxExecStreamsBeforeItReturns(t *testing.T) {
	_, sb := seededSandbox(t)
	log := &chunkLog{}
	firstWritten := make(chan struct{})
	var firstOnce sync.Once
	out := newRecordingWriter(log, func(chunk string) {
		if chunk == "first\n" {
			firstOnce.Do(func() { close(firstWritten) })
		}
	})
	errb := newRecordingWriter(log, nil)

	var (
		firstBeforeSecond atomic.Bool
		scriptFailed      atomic.Bool
	)
	prevStream := svdeps.GroupStream
	svdeps.GroupStream = func(string, *sandbox.Deps) cmdp.ExecStreamer {
		return &gatedStreamer{script: func(ctx context.Context, st *gatedStream) {
			if !st.send(ctx, st.stdout, "first\n") {
				scriptFailed.Store(true)
				return
			}
			if !awaitWrite(ctx, firstWritten) {
				scriptFailed.Store(true)
				return
			}
			firstBeforeSecond.Store(true)
			if !st.send(ctx, st.stdout, "second\n") {
				scriptFailed.Store(true)
				return
			}
		}}
	}
	t.Cleanup(func() { svdeps.GroupStream = prevStream })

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

	if scriptFailed.Load() {
		t.Fatal("the first chunk was not written before the stream produced its second chunk: " +
			"the verb collected the output instead of forwarding each chunk as it arrived")
	}
	if !firstBeforeSecond.Load() {
		t.Fatal("the stream never observed the first write before producing the second chunk")
	}
	if got := out.all(); got != "first\nsecond\n" {
		t.Fatalf("the guest's stdout reached the CLI as %q, want %q", got, "first\nsecond\n")
	}
	if n := out.count(); n != 2 {
		t.Errorf("the guest's two chunks arrived as %d write(s): the verb buffered the stream "+
			"instead of forwarding each chunk as it arrived", n)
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
// The script produces each chunk only after the previous chunk has been observed
// at the CLI's writers, so only one chunk is outstanding at a time and the order
// across the two channels is fixed by the gates, not by scheduler timing. That is
// the strongest observation a two-channel cmdp.ExecStream port allows.
//
// MUTATION: write all of stdout and only then all of stderr (the buffered body, or
// a streaming body that collects and re-emits per stream) -> red on the order
// "o1\n" then "e\n". Drain one channel to completion before touching the other ->
// red, because the script blocks on the gated chunk that the serialised verb never
// forwards.
func TestSandboxExecDoesNotReorderTheStreams(t *testing.T) {
	_, sb := seededSandbox(t)

	log := &chunkLog{}
	gates := map[string]chan struct{}{
		"o1\n": make(chan struct{}),
		"e\n":  make(chan struct{}),
		"o2\n": make(chan struct{}),
	}
	var (
		gateMu sync.Mutex
		closed = map[string]bool{}
	)
	markWritten := func(chunk string) {
		gateMu.Lock()
		defer gateMu.Unlock()
		if gate, ok := gates[chunk]; ok && !closed[chunk] {
			closed[chunk] = true
			close(gate)
		}
	}
	out := newRecordingWriter(log, markWritten)
	errb := newRecordingWriter(log, markWritten)

	var scriptFailed atomic.Bool
	prevStream := svdeps.GroupStream
	svdeps.GroupStream = func(string, *sandbox.Deps) cmdp.ExecStreamer {
		return &gatedStreamer{script: func(ctx context.Context, st *gatedStream) {
			// The guest's transcript: o1 to stdout, e to stderr, o2 to stdout.
			steps := []struct {
				ch   chan []byte
				data string
			}{
				{st.stdout, "o1\n"},
				{st.stderr, "e\n"},
				{st.stdout, "o2\n"},
			}
			for _, step := range steps {
				if !st.send(ctx, step.ch, step.data) || !awaitWrite(ctx, gates[step.data]) {
					scriptFailed.Store(true)
					return
				}
			}
		}}
	}
	t.Cleanup(func() { svdeps.GroupStream = prevStream })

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

	if scriptFailed.Load() {
		t.Fatal("a scripted chunk was not forwarded before the next was produced: the two " +
			"streams were serialised, so arrival order was lost")
	}
	timeline := log.snapshot()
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
		"no separator": {[]string{"sandbox-dev", "exec", "-dns=192.0.2.53", "sb-1", "/bin/true"},
			"needs -- before the command"},
		"no command": {[]string{"sandbox-dev", "exec", "-dns=192.0.2.53", "sb-1", "--"},
			"needs a command after --"},
		"no sandbox": {[]string{"sandbox-dev", "exec", "-dns=192.0.2.53"},
			"aiboxd sandbox-dev exec NAME -- CMD"},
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
	code, stdout, stderr := runSandbox(t, "sandbox-dev", "exec", sb.ID(), "--", "/bin/true")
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

// failingWriter refuses every write, simulating a closed stdout pipe.
type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

// postReturnWriter records whether a write happens after RunExec has returned.
type postReturnWriter struct {
	returned   atomic.Bool
	writes     atomic.Int32
	postReturn atomic.Bool
}

func (w *postReturnWriter) Write(p []byte) (int, error) {
	if w.returned.Load() {
		w.postReturn.Store(true)
	}
	w.writes.Add(1)
	return len(p), nil
}

// singleStreamer returns one fixed stream.
type singleStreamer struct{ stream cmdp.ExecStream }

func (s *singleStreamer) Start(context.Context, sandbox.Machine, cmdp.Command) (cmdp.ExecStream, error) {
	return s.stream, nil
}

// coordinatedErrorStream emits one stdout chunk and holds its stderr channel
// open until Close (or the test gate is released). It is the fixture that makes
// a leaked writer observable: without Close the stderr producer stays parked
// and can still write after RunExec returns.
type coordinatedErrorStream struct {
	stdout       chan []byte
	stderr       chan []byte
	gate         chan struct{}
	closed       chan struct{}
	producerDone chan struct{}
	closeOnce    sync.Once
	closeCalled  atomic.Bool
}

func newCoordinatedErrorStream() *coordinatedErrorStream {
	s := &coordinatedErrorStream{
		stdout:       make(chan []byte, 1),
		stderr:       make(chan []byte),
		gate:         make(chan struct{}),
		closed:       make(chan struct{}),
		producerDone: make(chan struct{}),
	}
	s.stdout <- []byte("out\n")
	close(s.stdout)
	go func() {
		defer close(s.producerDone)
		defer close(s.stderr)
		select {
		case <-s.closed:
			return
		case <-s.gate:
		}
		select {
		case s.stderr <- []byte("late stderr\n"):
		case <-s.closed:
			return
		}
	}()
	return s
}

func (s *coordinatedErrorStream) Stdout() <-chan []byte { return s.stdout }
func (s *coordinatedErrorStream) Stderr() <-chan []byte { return s.stderr }
func (s *coordinatedErrorStream) ContainerID() string   { return "ctr-1" }
func (s *coordinatedErrorStream) ExecID() string        { return "exec-1" }
func (s *coordinatedErrorStream) Wait(ctx context.Context) (cmdp.ExecResult, error) {
	select {
	case <-s.closed:
		return cmdp.ExecResult{}, errors.New("stream closed")
	case <-ctx.Done():
		return cmdp.ExecResult{}, ctx.Err()
	}
}
func (s *coordinatedErrorStream) Close() error {
	s.closeOnce.Do(func() {
		s.closeCalled.Store(true)
		close(s.closed)
	})
	return nil
}

// TestSandboxExecWriteErrorCoordinatesBothWriters: a failed stdout write must
// not let RunExec return while the stderr writer and Wait goroutine are still
// running. The stream's stderr channel stays open until Close, so returning
// early leaves a writer that can still fire after the call.
func TestSandboxExecWriteErrorCoordinatesBothWriters(t *testing.T) {
	_, sb := seededSandbox(t)
	stream := newCoordinatedErrorStream()
	prevStream := svdeps.GroupStream
	svdeps.GroupStream = func(string, *sandbox.Deps) cmdp.ExecStreamer {
		return &singleStreamer{stream: stream}
	}
	t.Cleanup(func() { svdeps.GroupStream = prevStream })
	t.Cleanup(func() { _ = stream.Close() })

	inv, err := sandboxInvocationFor(t, "exec", []string{sb.ID(), "--", "/bin/true"})
	if err != nil {
		t.Fatalf("build invocation: %v", err)
	}
	writeErr := errors.New("stdout write failed")
	inv.Stdout = failingWriter{err: writeErr}
	errw := &postReturnWriter{}
	inv.Stderr = errw

	code, runErr := svverbs.RunExec(t.Context(), inv)
	if code != options.ExitFail {
		t.Fatalf("exec exited %d, want %d", code, options.ExitFail)
	}
	if !errors.Is(runErr, writeErr) {
		t.Fatalf("exec error = %v, want %v", runErr, writeErr)
	}

	errw.returned.Store(true)
	close(stream.gate)
	select {
	case <-stream.producerDone:
	case <-time.After(time.Second):
		t.Fatal("stderr producer did not finish")
	}
	if !stream.closeCalled.Load() {
		t.Error("RunExec did not Close the stream after a write error: the stderr writer and Wait goroutine were left running")
	}
	if errw.postReturn.Load() {
		t.Error("the stderr writer wrote after RunExec returned: both writers were not coordinated before returning")
	}
}

// TestDemoExecDoesNotPrependSeparatorToGuestArgv pins the demo seam's argv
// shape: DemoExec already holds the guest argv, so it must hand RunExec
// [sandboxID, argv...] without a "--" token that RunExec would read as the
// guest command path. A guest argv that itself starts with "--" must survive.
//
// MUTATION: keep append([]string{sandboxID, "--"}, argv...) -> the streamer
// receives Path "--" instead of "/bin/sh".
func TestDemoExecDoesNotPrependSeparatorToGuestArgv(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	sb := createInRepo(t, deps, repo)
	streamer := scriptableStreamer(t, deps)
	control, ok := deps.GuestAgent.(cmdp.GuestAgent)
	if !ok {
		t.Fatalf("fake GuestAgent %T does not implement cmdp.GuestAgent", deps.GuestAgent)
	}
	cmdDeps := cmdp.Deps{Deps: *deps, Control: control, Stream: streamer}
	w := &svinvoke.DemoWiring{CmdDeps: &cmdDeps}

	var out, errb strings.Builder
	code, err := root.DemoExec(t.Context(), &options.Options{}, *deps, repo, w,
		sb.ID(), []string{"/bin/sh", "-c", "true"}, &out, &errb)
	if err != nil {
		t.Fatalf("demo exec: %v", err)
	}
	if code != options.ExitOK {
		t.Fatalf("demo exec exited %d, want %d (stderr %q)", code, options.ExitOK, errb.String())
	}
	if _, err := root.DemoExec(t.Context(), &options.Options{}, *deps, repo, w,
		sb.ID(), []string{"--", "literal"}, &out, &errb); err != nil {
		t.Fatalf("demo exec with a leading -- in the guest argv: %v", err)
	}
	starts := streamer.Starts()
	if len(starts) != 2 {
		t.Fatalf("the streamer started %d command(s), want 2", len(starts))
	}
	if starts[0].Path != "/bin/sh" {
		t.Errorf("guest command path = %q, want %q", starts[0].Path, "/bin/sh")
	}
	if got, want := strings.Join(starts[0].Args, " "), "-c true"; got != want {
		t.Errorf("guest command args = %q, want %q", got, want)
	}
	if starts[1].Path != "--" {
		t.Errorf("a guest argv starting with -- was rewritten to path %q, want %q", starts[1].Path, "--")
	}
	if got, want := strings.Join(starts[1].Args, " "), "literal"; got != want {
		t.Errorf("guest command args = %q, want %q", got, want)
	}
}

// TestDemoExecRefusesNilWiring: the exported demo seam must answer a nil wiring
// with an error, not a panic, so a caller that forgets to bind the command deps
// gets a clean failure instead of crashing the process.
func TestDemoExecRefusesNilWiring(t *testing.T) {
	deps, repo := seededRepo(t, nil)
	sb := createInRepo(t, deps, repo)
	for name, w := range map[string]*svinvoke.DemoWiring{
		"nil wiring":  nil,
		"nil CmdDeps": {},
	} {
		t.Run(name, func(t *testing.T) {
			var out, errb strings.Builder
			code, err := root.DemoExec(t.Context(), &options.Options{}, *deps, repo, w,
				sb.ID(), []string{"/bin/true"}, &out, &errb)
			if code != options.ExitFail {
				t.Fatalf("DemoExec with %s exited %d, want %d", name, code, options.ExitFail)
			}
			if err == nil {
				t.Fatalf("DemoExec with %s returned no error", name)
			}
		})
	}
}

// TestSandboxExecRefusesEmptyGuestArgv: commandFrom must not index argv[0] on
// an empty argv even if a caller bypasses the dispatch guard.
func TestSandboxExecRefusesEmptyGuestArgv(t *testing.T) {
	code, err := svverbs.RunExec(t.Context(), &svinvoke.Invocation{Args: []string{"sb-1"}})
	if code != options.ExitUsage {
		t.Fatalf("RunExec with no guest command exited %d, want %d", code, options.ExitUsage)
	}
	if err == nil {
		t.Fatal("RunExec with no guest command returned no error")
	}
}
