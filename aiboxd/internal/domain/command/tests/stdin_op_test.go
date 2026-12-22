package tests

import (
	"errors"
	"testing"
	"time"

	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/command/store"
)

// awaitStdinOpChan fails the test if ch does not close within the deadlock
// guard. It is a guard, not a delay: the expected paths close immediately.
func awaitStdinOpChan(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not happen within 5s (deadlock)", what)
	}
}

// TestStdinOpSerializesPerCommand pins the per-command stdin operation lock:
// one operation at a time for a record, independent across records, and the
// lock is released when the callback returns.
func TestStdinOpSerializesPerCommand(t *testing.T) {
	contended := make(chan struct{}, 1)
	g := store.NewCommandRegistry(store.WithStdinOpWait(func() {
		select {
		case contended <- struct{}{}:
		default:
		}
	}))
	rec1 := g.Put("sb", command.Meta{ID: "cmd_1"})
	rec2 := g.Put("sb", command.Meta{ID: "cmd_2"})

	entered := make(chan struct{})
	release := make(chan struct{})
	firstDone := make(chan struct{})
	go func() {
		_ = rec1.WithStdinOp(func() error {
			close(entered)
			<-release
			return nil
		})
		close(firstDone)
	}()
	awaitStdinOpChan(t, entered, "first stdin op entering")

	// A different command is not serialized behind rec1: the lock is per record.
	otherDone := make(chan struct{})
	go func() {
		_ = rec2.WithStdinOp(func() error { return nil })
		close(otherDone)
	}()
	awaitStdinOpChan(t, otherDone, "stdin op on another command")

	started := make(chan struct{})
	secondDone := make(chan struct{})
	go func() {
		close(started)
		_ = rec1.WithStdinOp(func() error { return nil })
		close(secondDone)
	}()
	awaitStdinOpChan(t, started, "second stdin op starting")
	// The first operation is parked on release; the hook fires only once the
	// second has found the op lock held, so it cannot have completed yet.
	awaitStdinOpChan(t, contended, "second stdin op contending on the op lock")
	select {
	case <-secondDone:
		t.Fatal("a second stdin operation on the same command completed while the first still held the op lock")
	default:
	}

	close(release)
	awaitStdinOpChan(t, firstDone, "first stdin op finishing")
	awaitStdinOpChan(t, secondDone, "second stdin op finishing")
}

// TestStdinOpReturnsErrorAndReleases: a refused operation returns its error and
// still releases the lock, so a later request is not blocked forever.
func TestStdinOpReturnsErrorAndReleases(t *testing.T) {
	g := command.NewCommandRegistry()
	rec := g.Put("sb", command.Meta{ID: "cmd_1"})
	sentinel := errors.New("refused")
	if err := rec.WithStdinOp(func() error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("WithStdinOp error = %v, want %v", err, sentinel)
	}
	ran := make(chan struct{})
	go func() {
		_ = rec.WithStdinOp(func() error {
			close(ran)
			return nil
		})
	}()
	awaitStdinOpChan(t, ran, "stdin op after a failed one")
}
