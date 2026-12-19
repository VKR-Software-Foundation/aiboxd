package httpapi

import (
	"sync"
	"testing"

	"aiboxd/internal/domain"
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
// aggregate (handlers_stdin.go), exactly as fs/write does (handlers_fs.go:140).
func TestBindCommandStdinRecordsTheGuestKeys(t *testing.T) {
	g := newCommandRegistry()
	rec := g.put("sb", CommandDTO{ID: "cmd_1"})

	if err := g.bindStdin(rec, "exec-1"); err != nil {
		t.Fatalf("bindStdin: %v", err)
	}

	if got := rec.stdinExecID(); got != "exec-1" {
		t.Fatalf("record execID = %q, want exec-1", got)
	}
}

func TestBindCommandStdinRefusesASecondBind(t *testing.T) {
	g := newCommandRegistry()
	rec := g.put("sb", CommandDTO{ID: "cmd_1"})
	if err := g.bindStdin(rec, "exec-1"); err != nil {
		t.Fatalf("first bindStdin: %v", err)
	}
	if err := g.bindStdin(rec, "exec-2"); err == nil {
		t.Fatal("a second bindStdin succeeded; the ledger would be counted against two processes")
	}
	// The first binding survives the refusal.
	if got := rec.stdinExecID(); got != "exec-1" {
		t.Fatalf("record execID = %q after a refused rebind, want the first exec-1", got)
	}
}

func TestBindCommandStdinRefusesAfterDataOrClose(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*commandRecord)
	}{
		{"after data", func(r *commandRecord) { r.ledger.commit(3) }},
		{"after close", func(r *commandRecord) { r.ledger.markClosed() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newCommandRegistry()
			rec := g.put("sb", CommandDTO{ID: "cmd_1"})
			tc.mutate(rec)
			if err := g.bindStdin(rec, "exec-1"); err == nil {
				t.Fatalf("bindStdin succeeded %s; the accepted count would be attached to a "+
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
// The replacement case is the subtle one: a NEW record under the same key is
// not the old one, and identity is what the caller holds.
func TestStdinHeldProvesIdentityNotExistence(t *testing.T) {
	g := newCommandRegistry()
	rec := g.put("sb", CommandDTO{ID: "cmd_1"})

	if !g.stdinHeld(rec) {
		t.Fatal("stdinHeld = false for a record that is in the map")
	}

	// A second record under the SAME key: the map no longer holds rec.
	g.mu.Lock()
	g.m[commandKey{"sb", "cmd_1"}] = &commandRecord{dto: CommandDTO{ID: "cmd_1"}}
	g.mu.Unlock()
	if g.stdinHeld(rec) {
		t.Fatal("stdinHeld = true for a record that was replaced under its key; identity is lost")
	}

	// And an id that is not in the map at all.
	if g.stdinHeld(&commandRecord{dto: CommandDTO{ID: "cmd_ghost"}}) {
		t.Fatal("stdinHeld = true for a record that was never put")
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
	g := newCommandRegistry()
	running := g.put("sb", CommandDTO{ID: "cmd_running"})
	g.bindStdin(running, "exec-1")

	finished := g.put("sb", CommandDTO{ID: "cmd_finished"})
	finished.finish(0)

	// Fill to the cap with finished records so the next put must evict.
	for i := 0; i < commandRegistryCap-2; i++ {
		r := g.put("sb", CommandDTO{ID: "cmd_fill_" + itoa(i)})
		r.finish(0)
	}
	// One more put is over the cap: the victim must be a FINISHED record.
	g.put("sb", CommandDTO{ID: "cmd_last"})

	if g.get("sb", "cmd_running") != running {
		t.Fatal("the running command with an open stdin was evicted while finished records " +
			"remained; the client would lose a pipe it could otherwise keep")
	}
	if g.get("sb", "cmd_last") == nil {
		t.Fatal("the record that triggered eviction is not in the map")
	}
}

// TestLedgerIsRaceFreeUnderConcurrentWriters drives the ledger from several
// goroutines so -race proves the mutex is where it claims to be. The route
// serialises per command, but the record is read by an eviction check that runs
// with NO record lock held, so the fields must not be touched outside stdinMu.
func TestLedgerIsRaceFreeUnderConcurrentWriters(t *testing.T) {
	g := newCommandRegistry()
	rec := g.put("sb", CommandDTO{ID: "cmd_1"})
	g.bindStdin(rec, "exec-1")

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				zero := 0
				plan := rec.planStdin(&zero, []byte("abc"), false)
				if plan.send {
					rec.commitStdin(len(plan.data))
				}
				_, _, _ = rec.stdinSnapshot()
				_ = g.stdinHeld(rec)
			}
		}()
	}
	wg.Wait()
}

// --- helpers ---------------------------------------------------------------

// stdinTestMachine is a machine handle the registry can carry. Only Ref matters
// here: the route hands it to the port, which the tests replace.
type stdinTestMachine struct{ ref domain.MachineRef }

func (m stdinTestMachine) Ref() domain.MachineRef          { return m.ref }
func (m stdinTestMachine) ConsoleLogs() []string           { return nil }
func (m stdinTestMachine) VsockPath() string               { return "" }
func (m stdinTestMachine) GuestNetwork() domain.Attachment { return domain.Attachment{} }
