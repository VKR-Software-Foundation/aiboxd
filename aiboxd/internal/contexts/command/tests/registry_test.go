package tests

import (
	"strconv"
	"sync"
	"testing"

	"aiboxd/internal/contexts/command"
)

// The registry side of the stdin route: binding the guest keys to a command
// record, the ledger the record carries, and the eviction check that has to
// happen AFTER a guest call rather than before it.

// TestBindCommandStdinRecordsTheGuestKeys pins the bind, and the two refusals
// that make the record's stdin single-owner.
//
// A second bind is refused because two Starts cannot be the same command: a
// record that accepted a second exec id would send one client's bytes into
// another client's process.
//
// A bind AFTER data or a close is refused for the same reason one step later:
// the ledger's accepted count is only meaningful for the process it was counted
// against, so a late bind would attach a fresh exec to a running total that
// belongs to a different one (or to nothing).
//
// The machine is NOT part of the bind: the record carries the sandbox's ref
// through the registry key, and the handler resolves the handle from the
// aggregate (handlers_stdin.go), exactly as fs/write does.
func TestBindCommandStdinRecordsTheGuestKeys(t *testing.T) {
	g := command.NewCommandRegistry()
	rec := g.Put("sb", command.Meta{ID: "cmd_1"})

	if err := g.BindStdin(rec, "exec-1"); err != nil {
		t.Fatalf("BindStdin: %v", err)
	}

	if got := rec.StdinExecID(); got != "exec-1" {
		t.Fatalf("record execID = %q, want exec-1", got)
	}
}

func TestBindCommandStdinRefusesASecondBind(t *testing.T) {
	g := command.NewCommandRegistry()
	rec := g.Put("sb", command.Meta{ID: "cmd_1"})
	if err := g.BindStdin(rec, "exec-1"); err != nil {
		t.Fatalf("first BindStdin: %v", err)
	}
	if err := g.BindStdin(rec, "exec-2"); err == nil {
		t.Fatal("a second BindStdin succeeded; the ledger would be counted against two processes")
	}
	// The first binding survives the refusal.
	if got := rec.StdinExecID(); got != "exec-1" {
		t.Fatalf("record execID = %q after a refused rebind, want the first exec-1", got)
	}
}

func TestBindCommandStdinRefusesAfterDataOrClose(t *testing.T) {
	for _, tc := range []struct {
		name string
		// mutate seeds the record the way a request sequence would have.
		mutate func(rec interface {
			CommitStdin(int)
			MarkStdinClosed()
		})
	}{
		{"after data", func(rec interface {
			CommitStdin(int)
			MarkStdinClosed()
		}) {
			rec.CommitStdin(3)
		}},
		{"after close", func(rec interface {
			CommitStdin(int)
			MarkStdinClosed()
		}) {
			rec.MarkStdinClosed()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := command.NewCommandRegistry()
			rec := g.Put("sb", command.Meta{ID: "cmd_1"})
			tc.mutate(rec)
			if err := g.BindStdin(rec, "exec-1"); err == nil {
				t.Fatalf("BindStdin succeeded %s; the accepted count would be attached to a "+
					"process it was never counted against", tc.name)
			}
		})
	}
}

// TestStdinHeldProvesIdentityNotExistence is the eviction check.
//
// A pointer that is still in the map is a command this server still knows; a
// pointer that was evicted must be DETECTED, because the write has already
// happened and the record's ledger would otherwise accept bytes for a command
// nobody can look up again — the client would then get no answer it can act on.
//
// The replacement case is the subtle one: a NEW record under the same key is not
// the old one, and identity is what the caller holds.
func TestStdinHeldProvesIdentityNotExistence(t *testing.T) {
	g := command.NewCommandRegistry()
	rec := g.Put("sb", command.Meta{ID: "cmd_1"})

	if !g.StdinHeld(rec) {
		t.Fatal("StdinHeld = false for a record that is in the map")
	}

	// A second record under the SAME key: the map no longer holds rec.
	g.Put("sb", command.Meta{ID: "cmd_1"})
	if g.StdinHeld(rec) {
		t.Fatal("StdinHeld = true for a record that was replaced under its key; identity is lost")
	}

	// And an id that is not in the map at all.
	ghost := g.Put("other", command.Meta{ID: "cmd_ghost"})
	_ = ghost
	if g.StdinHeld(nil) {
		t.Fatal("StdinHeld = true for a nil record")
	}
}

// TestEvictPrefersFinishedSoAnOpenStdinCommandSurvives pins decision 3.
//
// The registry's cap evicts the oldest FINISHED record first, so a running
// command — the only kind a client can write stdin to — survives the first pass
// even when it is older than a finished one. That is what makes "evict, do not
// pin" safe for the stdin route: the 128-hanging-processes scenario costs the
// client a pipe only when EVERY retained record is running.
func TestEvictPrefersFinishedSoAnOpenStdinCommandSurvives(t *testing.T) {
	g := command.NewCommandRegistry()
	running := g.Put("sb", command.Meta{ID: "cmd_running"})
	if err := g.BindStdin(running, "exec-1"); err != nil {
		t.Fatalf("BindStdin: %v", err)
	}

	finished := g.Put("sb", command.Meta{ID: "cmd_finished"})
	finished.Finish(0)

	// Fill to the cap with finished records so the next put must evict.
	for i := 0; i < command.RegistryCap-2; i++ {
		r := g.Put("sb", command.Meta{ID: "cmd_fill_" + strconv.Itoa(i)})
		r.Finish(0)
	}
	// One more put is over the cap: the victim must be a FINISHED record.
	g.Put("sb", command.Meta{ID: "cmd_last"})

	if g.Get("sb", "cmd_running") != running {
		t.Fatal("the running command with an open stdin was evicted while finished records " +
			"remained; the client would lose a pipe it could otherwise keep")
	}
	if g.Get("sb", "cmd_last") == nil {
		t.Fatal("the record that triggered eviction is not in the map")
	}
}

// TestLedgerIsRaceFreeUnderConcurrentWriters drives the ledger from several
// goroutines so -race proves the mutex is where it claims to be. The route
// serialises per command, but the record is read by an eviction check that runs
// with NO record lock held, so the fields must not be touched outside stdinMu.
func TestLedgerIsRaceFreeUnderConcurrentWriters(t *testing.T) {
	g := command.NewCommandRegistry()
	rec := g.Put("sb", command.Meta{ID: "cmd_1"})
	if err := g.BindStdin(rec, "exec-1"); err != nil {
		t.Fatalf("BindStdin: %v", err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				zero := 0
				plan := rec.PlanStdin(&zero, []byte("abc"), false)
				if plan.Send {
					rec.CommitStdin(len(plan.Data))
				}
				_, _, _ = rec.StdinSnapshot()
				_ = g.StdinHeld(rec)
			}
		}()
	}
	wg.Wait()
}

// TestRegistryReplaysAndFinishesACommand covers the record's other half: what
// the logs replay and the finish marker read.
func TestRegistryReplaysAndFinishesACommand(t *testing.T) {
	g := command.NewCommandRegistry()
	rec := g.Put("sb", command.Meta{ID: "cmd_1"})

	rec.AppendLog("stdout", "hello\n")
	rec.AppendLog("stdout", "")

	lines, exitCode, finished := rec.Snapshot()
	if len(lines) != 1 || lines[0].Stream != "stdout" || lines[0].Data != "hello\n" {
		t.Fatalf("replay = %+v, want one stdout record: an empty chunk is not a record", lines)
	}
	if exitCode != nil || finished {
		t.Fatal("a running command reported an exit code or finished")
	}

	rec.Finish(7)
	lines, exitCode, finished = rec.Snapshot()
	if !finished || exitCode == nil || *exitCode != 7 {
		t.Fatalf("snapshot after finish = (%v, %v), want a finished record with code 7", exitCode, finished)
	}
	if len(lines) != 1 {
		t.Fatal("finish changed the replay")
	}
}

// TestFailureIsKeptOnceAndBeatsALaterExitCode: a failed command has no exit code,
// and a recovery path that reaches the same failure again must not turn it into
// a result.
func TestFailureIsKeptOnceAndBeatsALaterExitCode(t *testing.T) {
	g := command.NewCommandRegistry()
	rec := g.Put("sb", command.Meta{ID: "cmd_1"})

	first := &command.Failure{Code: "stream_truncated", Message: "the stream ended early"}
	rec.Fail(first)
	rec.Fail(&command.Failure{Code: "other", Message: "second"})
	rec.Finish(0)

	if got := rec.Failure(); got != first {
		t.Fatalf("Failure = %+v, want the first failure kept", got)
	}
	_, exitCode, finished := rec.Snapshot()
	if !finished {
		t.Fatal("a failed command is not finished; the marker would answer 409 forever")
	}
	if exitCode != nil {
		t.Fatalf("exit code = %v for a failed command, want none", *exitCode)
	}
}

// TestReplayDropsAtTheCap: the replay is bounded, and the truncation is
// observable rather than silent.
func TestReplayDropsAtTheCap(t *testing.T) {
	g := command.NewCommandRegistry()
	rec := g.Put("sb", command.Meta{ID: "cmd_1"})

	rec.AppendLog("stdout", "0123456789")
	rec.AppendLog("stdout", string(make([]byte, command.LogCapBytes)))
	if !rec.Truncated() {
		t.Fatal("Truncated = false after writing past the cap")
	}
	lines, _, _ := rec.Snapshot()
	total := 0
	for _, l := range lines {
		total += len(l.Data)
	}
	if total != command.LogCapBytes {
		t.Fatalf("replay holds %d bytes, want exactly the %d-byte cap", total, command.LogCapBytes)
	}
}
