package tests

import (
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
	"context"
	"errors"
	"sync"
	"testing"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/shared/kernel"
)

// TestFakeStreamerScriptsNonZeroExit pins the two halves of scripting a
// non-zero exit through the fake.
//
// The first half is the reason the script exists at all: a conformance driver
// must be able to observe a NON-ZERO exit code through the real SDK, and a
// streamer whose only exit code is one constant cannot produce one for a command
// that should exit non-zero. The scripted queue gives each Start the next
// Runnable, so a sequential driver sees 0 then 7 without the fake ever reading
// the command string.
//
// The second half is the exit code ARRIVING UNCHANGED. The value is the guest's
// exit code, not a raw wait status: a >>8 anywhere in this path would turn 7
// into 0 and 137 into 1, and the SDK would report a successful command for a
// failing one. This test asserts the exact scripted number for that reason.
func TestFakeStreamerScriptsNonZeroExit(t *testing.T) {
	rec := fake.NewRecorder()
	s := fake.NewStreamer(rec)
	s.SetScript([]fake.Step{
		{Stdout: []byte("hello\n"), ExitCode: 0},
		{ExitCode: 7},
		{ExitCode: 137},
	})

	ctx := context.Background()
	m, err := fake.NewRuntime(rec).Boot(ctx, sandbox.BootSpec{SandboxID: "sb-1"})
	if err != nil {
		t.Fatal(err)
	}

	want := []struct {
		stdout string
		code   int
	}{
		{"hello\n", 0},
		{"", 7},
		{"", 137},
	}
	for i, w := range want {
		st, err := s.Start(ctx, m, command.Command{Path: "sh", Args: []string{"-c", "exit 7"}})
		if err != nil {
			t.Fatalf("Start %d: %v", i, err)
		}
		var got string
		for chunk := range st.Stdout() {
			got += string(chunk)
		}
		res, err := st.Wait(ctx)
		if err != nil {
			t.Fatalf("Wait %d: %v", i, err)
		}
		if err := st.Close(); err != nil {
			t.Fatalf("Close %d: %v", i, err)
		}
		if got != w.stdout {
			t.Errorf("Start %d stdout = %q, want %q", i, got, w.stdout)
		}
		// A >>8 on the scripted exit would yield 0 here (7>>8 == 0,
		// 137>>8 == 0), so this is the assertion that catches a raw wait
		// status leaking through.
		if int(res.ExitCode) != w.code {
			t.Errorf("Start %d exitCode = %d, want %d (a >>8 would yield %d)",
				i, int(res.ExitCode), w.code, w.code>>8)
		}
	}
}

// TestFakeStreamerScriptExhaustedFallsBackToTheLastStep: a driver that runs
// more commands than the script has steps must not hang or fail — the last step
// repeats, exactly as SetExitCode's value applies to every subsequent Start.
func TestFakeStreamerScriptExhaustedFallsBackToTheLastStep(t *testing.T) {
	rec := fake.NewRecorder()
	s := fake.NewStreamer(rec)
	s.SetScript([]fake.Step{{ExitCode: 3}})

	ctx := context.Background()
	m, err := fake.NewRuntime(rec).Boot(ctx, sandbox.BootSpec{SandboxID: "sb-1"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		st, err := s.Start(ctx, m, command.Command{Path: "x"})
		if err != nil {
			t.Fatalf("Start %d: %v", i, err)
		}
		res, err := st.Wait(ctx)
		_ = st.Close()
		if err != nil {
			t.Fatalf("Wait %d: %v", i, err)
		}
		if int(res.ExitCode) != 3 {
			t.Fatalf("Start %d exitCode = %d, want the repeated 3", i, int(res.ExitCode))
		}
	}
}

// TestFakeStreamerSetScriptDoesNotAliasTheCaller: the script is copied the way
// SetChunks copies, so a caller mutating its slice afterwards cannot change what
// the fake will run.
func TestFakeStreamerSetScriptDoesNotAliasTheCaller(t *testing.T) {
	rec := fake.NewRecorder()
	s := fake.NewStreamer(rec)
	script := []fake.Step{{Stdout: []byte("a\n"), ExitCode: 0}}
	s.SetScript(script)
	script[0].ExitCode = 99
	script[0].Stdout[0] = 'z'

	ctx := context.Background()
	m, err := fake.NewRuntime(rec).Boot(ctx, sandbox.BootSpec{SandboxID: "sb-1"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.Start(ctx, m, command.Command{Path: "x"})
	if err != nil {
		t.Fatal(err)
	}
	var got string
	for chunk := range st.Stdout() {
		got += string(chunk)
	}
	res, err := st.Wait(ctx)
	_ = st.Close()
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("exitCode = %d after the caller mutated the script, want 0", int(res.ExitCode))
	}
	if got != "a\n" {
		t.Fatalf("stdout = %q after the caller mutated the script, want %q", got, "a\n")
	}
}

// TestFakeStreamerCallsStartsConcurrently proves Start is safe under -race. The
// script is a shared queue, so concurrent Start calls are exactly the access
// this test drives.
func TestFakeStreamerCallsStartsConcurrently(t *testing.T) {
	rec := fake.NewRecorder()
	s := fake.NewStreamer(rec)
	s.SetScript([]fake.Step{{ExitCode: 0}, {ExitCode: 7}})
	s.SetChunks([]byte("x\n"))

	ctx := context.Background()
	m, err := fake.NewRuntime(rec).Boot(ctx, sandbox.BootSpec{SandboxID: "sb-1"})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err := s.Start(ctx, m, command.Command{Path: "x"})
			if err != nil {
				t.Errorf("Start: %v", err)
				return
			}
			for range st.Stdout() {
			}
			if _, err := st.Wait(ctx); err != nil {
				t.Errorf("Wait: %v", err)
			}
			_ = st.Close()
		}()
	}
	wg.Wait()

	if got := len(s.Starts()); got != 8 {
		t.Fatalf("Starts() = %d, want 8", got)
	}
}

// TestFakeRecorderIsSafeUnderConcurrentUse states the recorder's contract: with
// two goroutines recording and one snapshotting, no call may be lost and Calls
// must hand out a consistent slice.
//
// The race is the point. Before the mutex, r.calls append-by-append from two
// goroutines is a data race, and `go test -race` (run in the gate, not by this
// test) fails on it. This test exists as the deterministic companion: it asserts
// the LIBRARY property ("32 calls recorded"), so the mutex is not merely a
// silencer for the detector.
func TestFakeRecorderIsSafeUnderConcurrentUse(t *testing.T) {
	r := fake.NewRecorder()
	const each = 16

	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < each; j++ {
				r.Record("x")
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < each; j++ {
			_ = r.Calls()
		}
	}()
	wg.Wait()

	if got := len(r.Calls()); got != 2*each {
		t.Fatalf("recorded %d calls, want %d (a lost append)", got, 2*each)
	}
}

// TestFakeStreamerFailStartDoesNotConsumeTheScript: a Start that fails records
// the attempt and returns the error; it must not consume a script step, or a
// driver that retries would shift every later command's exit code.
func TestFakeStreamerFailStartDoesNotConsumeTheScript(t *testing.T) {
	rec := fake.NewRecorder()
	s := fake.NewStreamer(rec)
	s.SetScript([]fake.Step{{ExitCode: 5}})
	boom := errors.New("start refused")
	s.FailStart(boom)

	ctx := context.Background()
	m, err := fake.NewRuntime(rec).Boot(ctx, sandbox.BootSpec{SandboxID: "sb-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Start(ctx, m, command.Command{Path: "x"}); !errors.Is(err, boom) {
		t.Fatalf("Start = %v, want boom", err)
	}

	s.FailStart(nil)
	st, err := s.Start(ctx, m, command.Command{Path: "x"})
	if err != nil {
		t.Fatalf("Start after clearing the failure: %v", err)
	}
	res, err := st.Wait(ctx)
	_ = st.Close()
	if err != nil {
		t.Fatal(err)
	}
	if kernel.ExitCode(res.ExitCode) != 5 {
		t.Fatalf("exitCode = %d, want the un-consumed 5", int(res.ExitCode))
	}
}
