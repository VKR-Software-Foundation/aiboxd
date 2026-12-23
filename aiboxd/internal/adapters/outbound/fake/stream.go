package fake

import (
	"context"
	"strconv"
	"sync"
	"time"

	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"aiboxd/internal/shared/kernel"
)

// Streamer fakes command.ExecStreamer.
//
// It is scriptable per Start: the chunks, the delay between them and the exit
// code can all be set, because the only thing the streaming port is FOR is
// arrival timing. A fake that emitted everything at once could not distinguish a
// writer that flushes per chunk from one that buffers until EOF, which is the
// behaviour the HTTP layer is built on.
//
// Defaults are chosen so the zero wiring works: stdout yields one "ok\n" chunk,
// stderr yields nothing, and the exit code is 0.
//
// # Scripted, not a shell
//
// SetScript replaces the single exitCode with a QUEUE of Steps, each Start
// taking the next one. It is a scripted double: the fake does not read the
// command string, does not interpret echo/exit/cat, and knows nothing about
// shell syntax. Each Start pops the next step and reports what that step says,
// which is enough for a sequential conformance driver to observe a 0 command and
// then a non-zero one through the real SDK without this package pretending to be
// a shell — a fake that parsed `exit 7` and answered 7 would prove only that it
// had been taught the string, not that the route preserves a non-zero code.
type Streamer struct {
	Rec *Recorder

	mu         sync.Mutex
	chunks     [][]byte
	chunkDelay time.Duration
	exitCode   kernel.ExitCode
	// script, when non-nil, supersedes chunks/exitCode: each Start takes the
	// next Step before scriptNext and repeats the last one once exhausted, so a
	// driver that runs more commands than scripted still terminates.
	script     []Step
	scriptNext int
	startErr   error
	waitErr    error
	// waitDelay makes Wait block before returning, after recording
	// "stream.Wait". It exists so a test can hold Wait outstanding while the
	// handler reaches Close on the detach branch — the one path where the two
	// genuinely overlap.
	waitDelay time.Duration

	starts []command.Command
	// startSeq mints the exec ids. It is guarded by mu (Start holds it), and it
	// exists because the guest's process map is keyed by exec id, so two Starts
	// must not collide (kata mints them at nextExecSeq, called from
	// internal/adapters/outbound/runtime/kata/guest/execstream/execstream.go's Stream and guest/agent_exec.go's Exec).
	startSeq int
}

// Step is one scripted Start: what it writes to stdout and the exit code it
// reports. It is a value, not a rule, and carries no command: the fake never
// looks at the command to decide the outcome.
type Step struct {
	Stdout   []byte
	ExitCode kernel.ExitCode
}

// NewStreamer returns a streamer recording on rec.
//
// rec is the SHARED recorder, not a private log: ordering assertions across
// adapters (create, boot, exec, stream, close) only work if every fake appends to
// the same one with the same label vocabulary.
func NewStreamer(rec *Recorder) *Streamer {
	return &Streamer{Rec: rec, chunks: [][]byte{[]byte("ok\n")}}
}

// SetChunks replaces what stdout yields, one channel send per chunk.
func (s *Streamer) SetChunks(chunks ...[]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chunks = make([][]byte, len(chunks))
	copy(s.chunks, chunks)
}

// SetScript replaces the single exit code with a queue of Steps, each Start
// taking the next one. It is the scripting a conformance driver needs: a
// deterministic 0 followed by a non-zero, without the fake interpreting the
// command (see the type doc).
//
// The steps are COPIED, so a caller mutating its slice after this call cannot
// change what the fake will report.
func (s *Streamer) SetScript(steps []Step) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.script = make([]Step, len(steps))
	for i, st := range steps {
		s.script[i] = Step{
			Stdout:   append([]byte(nil), st.Stdout...),
			ExitCode: st.ExitCode,
		}
	}
	s.scriptNext = 0
}

// SetChunkDelay sets the pause before each chunk is delivered.
//
// The delay is what makes arrival observable: a caller can assert it saw the
// first chunk before the stream ended instead of only that the bytes exist.
func (s *Streamer) SetChunkDelay(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chunkDelay = d
}

// SetExitCode sets the code Wait reports. It takes a kernel.ExitCode, not an
// int, so a caller cannot accidentally pass a raw wait status through an
// untyped literal without the type being visible at the call site.
func (s *Streamer) SetExitCode(code kernel.ExitCode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.exitCode = code
}

// FailStart makes every subsequent Start return err.
func (s *Streamer) FailStart(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.startErr = err
}

// FailWait makes every subsequent Wait return err.
func (s *Streamer) FailWait(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waitErr = err
}

// SetWaitDelay makes every subsequent Wait block for d after recording
// "stream.Wait". A test uses it to hold Wait outstanding while the handler
// reaches Close on the detach branch — the one path where the two genuinely
// overlap — so that tolerance is exercised rather than assumed.
func (s *Streamer) SetWaitDelay(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waitDelay = d
}

// Starts returns the commands passed to Start, in order.
func (s *Streamer) Starts() []command.Command {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]command.Command, len(s.starts))
	copy(out, s.starts)
	return out
}

// Start records the launch and returns a stream primed with the current script.
func (s *Streamer) Start(_ context.Context, _ sandbox.Machine, cmd command.Command) (command.ExecStream, error) {
	s.Rec.Record("stream.Start")

	s.mu.Lock()
	defer s.mu.Unlock()
	s.starts = append(s.starts, cmd)
	if s.startErr != nil {
		// A refused Start does not consume a script step: a driver that retries
		// must not shift every later command's exit code.
		return nil, s.startErr
	}

	script := s.takeScript()
	// The exec id is unique per Start, exactly as the real adapter's is: the
	// guest's process map is keyed by it, so two Starts of the same command must
	// not share one (kata's nextExecSeq, called by
	// internal/adapters/outbound/runtime/kata/guest/execstream/execstream.go's Stream and
	// guest/agent_exec.go's Exec). The counter is taken under s.mu, which Start already
	// holds, so no second lock is needed.
	s.startSeq++
	execID := "exec-" + strconv.Itoa(s.startSeq)
	st := &execStream{
		owner:    s,
		script:   script,
		execID:   execID,
		stdoutCh: make(chan []byte, len(script.chunks)+1),
		stderrCh: make(chan []byte, 1),
		closed:   make(chan struct{}),
	}
	st.stdout = st.stdoutCh
	st.stderr = st.stderrCh
	go st.pump()
	return st, nil
}

// takeScript builds the copy of the script one Start was given, so a later
// SetChunks/SetScript affects the next Start and not a stream in flight.
//
// Callers hold s.mu. When a script is set, the next step wins and the index
// advances; once exhausted the last step repeats, which keeps
// TestFakeStreamerScriptExhaustedFallsBackToTheLastStep true for a driver that
// runs more commands than were scripted.
func (s *Streamer) takeScript() *streamScript {
	if len(s.script) > 0 {
		i := s.scriptNext
		if i >= len(s.script) {
			i = len(s.script) - 1
		}
		s.scriptNext++
		step := s.script[i]
		var chunks [][]byte
		if len(step.Stdout) > 0 {
			chunks = [][]byte{append([]byte(nil), step.Stdout...)}
		}
		return &streamScript{
			chunks: chunks,
			delay:  s.chunkDelay,
			exit:   step.ExitCode,
		}
	}

	script := &streamScript{
		chunks: make([][]byte, len(s.chunks)),
		delay:  s.chunkDelay,
		exit:   s.exitCode,
	}
	copy(script.chunks, s.chunks)
	return script
}

var _ command.ExecStreamer = (*Streamer)(nil)

// streamScript is the copy of the script one Start was given, so a later
// SetChunks affects the next Start and not a stream already in flight.
type streamScript struct {
	chunks [][]byte
	delay  time.Duration
	exit   kernel.ExitCode
}

// execStream is the fake's command.ExecStream.
type execStream struct {
	owner  *Streamer
	script *streamScript

	stdout chan []byte
	stderr chan []byte

	// execID is the guest-side key of this Start, unique per streamer. It is
	// immutable, so ExecID is safe from any goroutine and after Close.
	execID string

	stdoutCh chan []byte
	stderrCh chan []byte

	// closed is closed by Close; the pump stops sending when it is.
	closed    chan struct{}
	closeOnce sync.Once
}

// pump delivers the scripted chunks, then closes both channels at EOF.
//
// Closing here, at the producer, is the fake honouring the same rule the real
// adapter honours: channels are closed by the producer at end of stream, never
// by the consumer. The channels are buffered to len(chunks)+1 so the pump can
// finish and close even when the consumer starts reading after the script ran;
// a consumer slower than that blocks the pump, which is the same backpressure
// the real adapter applies.
func (st *execStream) pump() {
	defer close(st.stdout)
	defer close(st.stderr)
	for _, chunk := range st.script.chunks {
		if st.script.delay > 0 {
			select {
			case <-time.After(st.script.delay):
			case <-st.closed:
				return
			}
		}
		out := make([]byte, len(chunk))
		copy(out, chunk)
		select {
		case <-st.closed:
			return
		default:
		}
		st.stdout <- out
	}
}

// Stdout implements command.ExecStream.
func (st *execStream) Stdout() <-chan []byte { return st.stdout }

// Stderr implements command.ExecStream.
func (st *execStream) Stderr() <-chan []byte { return st.stderr }

// ContainerID implements command.ExecStream. It is the one container the fake's
// guest has, the same id the real adapter uses, so a test that binds these keys
// to a command record sees the value the guest would be addressed with.
func (st *execStream) ContainerID() string { return fakeContainerID }

// ExecID implements command.ExecStream: the unique key this Start was given.
func (st *execStream) ExecID() string { return st.execID }

// fakeContainerID is the fake's single guest container. It is a constant rather
// than a per-machine value because the fake has no containers to tell apart; the
// real adapter has the same "one sandbox, one container" shape (the containerID
// constant in internal/adapters/outbound/runtime/kata/guest/agent.go).
const fakeContainerID = "ctr-1"

// Wait records the wait and reports the scripted exit code.
//
// A non-zero code is a result, not an error, exactly as for the real adapter.
func (st *execStream) Wait(_ context.Context) (command.ExecResult, error) {
	st.owner.Rec.Record("stream.Wait")
	st.owner.mu.Lock()
	err := st.owner.waitErr
	delay := st.owner.waitDelay
	code := st.script.exit
	st.owner.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	if err != nil {
		return command.ExecResult{}, err
	}
	return command.ExecResult{ExitCode: code}, nil
}

// Close records the close and stops the pump. It is safe twice and does not
// record a second time.
func (st *execStream) Close() error {
	st.closeOnce.Do(func() {
		st.owner.Rec.Record("stream.Close")
		close(st.closed)
	})
	return nil
}
