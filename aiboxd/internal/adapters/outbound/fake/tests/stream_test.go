package tests

import (
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"context"
	"reflect"
	"testing"
	"time"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/shared/kernel"
)

// TestFakeStreamerRecordsLifecycle pins the fake streamer's two jobs.
//
// First, it must record its lifecycle on the SHARED recorder, not a private log:
// ordering assertions across adapters (an HTTP test proving the first log line
// flushes before the stream ends) are only possible if the stream, the agent and
// the runtime all write to the same recorder with the same vocabulary.
//
// Second, it must be scriptable: the chunks, and the delay between them, are what
// let a caller observe chunks ARRIVING, not merely being present at the end. A
// fake that dumped everything at once could not tell a flushing writer from one
// that buffers to EOF.
func TestFakeStreamerRecordsLifecycle(t *testing.T) {
	rec := fake.NewRecorder()
	s := fake.NewStreamer(rec)
	s.SetChunks([]byte("first\n"), []byte("second\n"))
	s.SetChunkDelay(5 * time.Millisecond)

	m, err := fake.NewRuntime(rec).Boot(context.Background(), sandbox.BootSpec{SandboxID: "sb-1"})
	if err != nil {
		t.Fatal(err)
	}

	st, err := s.Start(context.Background(), m, command.Command{Path: "/bin/sh"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	var got []string
	for chunk := range st.Stdout() {
		got = append(got, strings_(chunk))
	}
	res, err := st.Wait(context.Background())
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if want := []string{"first\n", "second\n"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Stdout chunks = %q, want %q", got, want)
	}
	if res.ExitCode != 0 {
		t.Fatalf("ExitCode = %d, want the default 0", res.ExitCode)
	}

	// The lifecycle must be visible on the shared recorder, in order.
	want := []string{"stream.Start", "stream.Wait", "stream.Close"}
	calls := rec.Calls()
	var streamCalls []string
	for _, c := range calls {
		if len(c) > 7 && c[:7] == "stream." {
			streamCalls = append(streamCalls, c)
		}
	}
	if !reflect.DeepEqual(streamCalls, want) {
		t.Fatalf("stream labels on the shared recorder = %v, want %v (all calls: %v)",
			streamCalls, want, calls)
	}

	// The command it was handed is kept, so a test can assert what was started
	// rather than only that something was.
	execs := s.Starts()
	if len(execs) != 1 || execs[0].Path != "/bin/sh" {
		t.Fatalf("Starts() = %+v, want the /bin/sh command once", execs)
	}
}

// TestFakeStreamerWaitReturnsTheScriptedExitCode pins that the exit code is a
// scriptable field and passes through unchanged, so a caller-side transport test
// can drive an arbitrary code (137 included) without a guest.
func TestFakeStreamerWaitReturnsTheScriptedExitCode(t *testing.T) {
	rec := fake.NewRecorder()
	s := fake.NewStreamer(rec)
	s.SetExitCode(kernel.ExitCode(137))
	s.SetChunks([]byte("partial\n"))

	m, err := fake.NewRuntime(rec).Boot(context.Background(), sandbox.BootSpec{SandboxID: "sb-1"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.Start(context.Background(), m, command.Command{Path: "/bin/sh"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = st.Close() }()

	res, err := st.Wait(context.Background())
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if got := int(res.ExitCode); got != 137 {
		t.Fatalf("ExitCode = %d, want the scripted 137", got)
	}
}

// TestFakeStreamerExposesTheGuestKeysItStarted pins the two accessors the stdin
// route needs to name a running exec without holding its stream.
//
// MUTATION this turns red: returning "" from either accessor (or not
// implementing them at all, which fails the command.ExecStream assertion in
// stream.go). With an empty exec id the stdin route would address a process the
// guest does not have, and it would answer 400 command_stdin_unavailable for a
// command that is running perfectly well.
//
// The values are the fake's own, not the kata adapter's: the fake must say what
// it started, and every Start must be distinct so a record bound to one command
// cannot be mistaken for another's.
func TestFakeStreamerExposesTheGuestKeysItStarted(t *testing.T) {
	rec := fake.NewRecorder()
	s := fake.NewStreamer(rec)
	m, err := fake.NewRuntime(rec).Boot(context.Background(), sandbox.BootSpec{SandboxID: "sb-keys"})
	if err != nil {
		t.Fatal(err)
	}

	first, err := s.Start(context.Background(), m, command.Command{Path: "/bin/cat"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = first.Close() }()
	second, err := s.Start(context.Background(), m, command.Command{Path: "/bin/cat"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = second.Close() }()

	for i, st := range []command.ExecStream{first, second} {
		if st.ContainerID() == "" {
			t.Fatalf("stream %d: ContainerID() is empty; the stdin route cannot name the container "+
				"the guest process lives in (command.ExecStream.ContainerID)", i)
		}
		if st.ExecID() == "" {
			t.Fatalf("stream %d: ExecID() is empty; WriteStdin would address a process the guest "+
				"does not have (kata agent.pb.go:1616-1618)", i)
		}
	}
	if first.ExecID() == second.ExecID() {
		t.Fatalf("two Starts report the same ExecID %q; the guest's process map is keyed by it "+
			"(kata mints them at nextExecSeq)", first.ExecID())
	}
	if got := first.ContainerID(); got != "ctr-1" {
		t.Fatalf("ContainerID() = %q, want the fake container %q", got, "ctr-1")
	}
}

// strings_ is a one-line conversion kept local so the assertions read as strings
// without importing bytes for a single call.
func strings_(b []byte) string { return string(b) }
