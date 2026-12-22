package store

import (
	"errors"
	"fmt"
)

// The stdin ledger: what this server has already delivered to one guest
// process.
//
// It exists because the GUEST KEEPS NO POSITION. kata-agent's
// WriteStreamRequest carries ContainerId, ExecId and Data and nothing else
// (agent.pb.go:1611-1619), so "skip the bytes you already have" cannot be a
// parameter — the guest appends whatever it is given. The pinned SDK, however,
// sends an explicit `offset` and retries a write that may already have landed
// (api-client.js:445-509: "With `offset`, the request is safe to resend (the
// server skips bytes it already has)"). Honouring that promise is therefore
// aiboxd's job, and this is where the running total lives.
//
// # State
//
//	accepted  bytes the guest has taken so far — the client's next offset
//	closed    CloseStdin was called (or requested): the pipe is done
//	poisoned  a write failed part-way or the guest took fewer bytes than were
//	          sent, so there is a HOLE the client cannot fill by resending
//
// # Why poisoning rather than a lower total
//
// If the guest accepts 3 of 8 bytes, the client's next offset is 3 and the bytes
// at 3..8 are gone from this server's memory. Reporting a total of 0 (pretending
// the call never happened) would be a lie about bytes the guest already
// consumed; reporting 8 would be a lie about bytes it never saw; reporting 3 is
// the truth and leaves the client's next write starting on a gap it may send
// again. So the partial is REPORTED and the pipe is POISONED: the next request
// that needs to write is refused with ErrStdinUnavailable, which the SDK treats
// as a closed pipe and stops on (pipe-stdin.js:93-97) instead of retrying into a
// corrupt stdin.
//
// # Locking
//
// Two locks, one order: stdinOpMu -> stdinMu.
//
// stdinOpMu (on the record) serializes an ENTIRE stdin request for one command:
// plan, the guest WriteStdin/CloseStdin RPCs, and the ledger commit/poison/
// mark-closed. Without it two concurrent requests could both plan the same
// suffix from the same accepted total (duplicating bytes at the guest) or both
// send CloseStdin (not idempotent at the guest). A second request waits on
// stdinOpMu and then re-plans against the updated ledger, so an exact resend is
// a no-op. It is per record, so other commands' stdin is unaffected.
//
// stdinMu guards the ledger and guest keys themselves and is a LEAF lock: it is
// taken only inside a stdinOpMu operation and never held across a guest call.
// It is a SEPARATE mutex from recMu, and that is not a style choice. The
// registry's eviction path takes recMu while holding the registry's mu
// (registry.go: evictLocked -> rec.Snapshot), so the existing order is
// g.mu -> recMu. A stdin path that took recMu and then needed g.mu would invert
// it and deadlock. Taking stdinMu instead keeps the ledger off both chains.
//
// stdinOpMu is likewise never taken while holding g.mu: eviction does not touch
// it (it takes only g.mu -> recMu), so eviction never waits on guest I/O, and
// the route releases stdinOpMu before its post-guest StdinHeld check takes
// g.mu alone.

// The ledger's two client-facing refusals.
//
// They are sentinels rather than pre-built wire errors for the same reason the
// lifecycle's refusals are: an error value built here would have to choose an
// HTTP status, which is the adapter's table. The adapter maps them — ErrBadStdinOffset
// to 400 bad_request, ErrStdinUnavailable to (400, command_stdin_unavailable),
// the pair pipe-stdin.js:93-97 treats as "stop piping".
var (
	// ErrBadStdinOffset refuses an offset that cannot name a position: negative,
	// or past the bytes this server has already delivered.
	ErrBadStdinOffset = errors.New("stdin offset is not a position in the stream")
	// ErrStdinUnavailable refuses a write to a pipe that is closed or poisoned.
	ErrStdinUnavailable = errors.New("stdin is no longer accepting input for this command")
)

// stdinPlan is what one request should do to the guest, decided from the
// ledger and the request without holding any lock across a guest call.
type stdinPlan struct {
	// data is the portion of the request's bytes that has not been accepted
	// yet. Empty when there is nothing to send.
	data []byte
	// close is whether CloseStdin must be called after data.
	close bool
	// send is whether WriteStdin must be called. It is false for a probe, for
	// an exact resend, and for a close with no data — i.e. whenever calling it
	// would either be a no-op or (for empty data) a guest-side CLOSE, since an
	// empty WriteStreamRequest closes stdin (rpc.rs:739-761).
	send bool
	// err is the client-facing refusal, or nil.
	err error
}

// stdinLedger is one command's stdin state. It is embedded in the record and
// guarded by the record's stdinMu.
type stdinLedger struct {
	accepted int
	closed   bool
	poisoned bool
}

// plan decides what to do with one request. It is PURE: it reads the ledger and
// returns a decision, changing nothing. The caller commits afterwards, so no
// lock is held across the guest call and a failed write is committed with the
// count the guest actually reported.
//
// The table, exactly. `o` is the offset as the client sent it and `acc` the
// bytes already accepted; the buffer `Y` is fresh each request, so its first
// byte lands at stream position o.
//
//	o absent, data:Y    -> skip 0, send Y                  (first write)
//	o == acc, data:Y    -> skip 0, send Y                  (normal next write)
//	o + len(Y) <= acc   -> no guest call, 200, total = acc (exact resend)
//	o < acc < o+len(Y)  -> skip acc-o, send Y[acc-o:]      (partial resend)
//	o > acc, data:Y     -> 400 bad_request                 (a gap)
//	{} probe            -> no guest call, 200, total = acc
//	{close:true}        -> send any suffix, then close; repeatable
//	close/probe on done -> 200 with the total, nothing written
//	write on done       -> 400 command_stdin_unavailable
//
// offset ABSENT is 0, not "unknown": the SDK sends the field only when it has
// one (api-client.js:458-462 leaves it undefined on the probe), and a first
// write legitimately has none. So absent and 0 are the same request, and both
// are answered with the running total, which is 0 before the first byte.
//
// A closed or poisoned pipe answers ErrStdinUnavailable for a request that would
// WRITE — one carrying bytes the pipe does not already have. A probe, a close and
// a pure resend are still answered with the total: the bytes exist, and the SDK
// asks for the offset before it decides to close (command.js:340, 350-358).
func (l stdinLedger) plan(offset *int, data []byte, close bool) stdinPlan {
	// A NEGATIVE offset cannot name a position in a byte stream. It is refused
	// (bad_request) rather than clamped to 0, because clamping would silently
	// resend from the start. Checked first because it is meaningless whatever
	// the pipe's state.
	if offset != nil && *offset < 0 {
		return stdinPlan{err: fmt.Errorf("%w: %d is negative; there is no such position in a byte stream",
			ErrBadStdinOffset, *offset)}
	}

	// o is the client's position: the offset it sent, or 0 when it sent none
	// (api-client.js:461 drops the key when it has no offset). A first write
	// legitimately has none.
	o := 0
	if offset != nil {
		o = *offset
	}

	// A GAP is a client error ONLY when the request carries bytes. With nothing
	// to write there is nothing to place after the gap, so refusing it would
	// turn a harmless retry into a 400 — and the SDK POISONS its pipe on any
	// 4xx it cannot cleanly attribute (command.js:377-379), which would kill a
	// working stdin over a probe.
	if o > l.accepted && len(data) > 0 {
		return stdinPlan{err: fmt.Errorf("%w: offset %d is past the %d bytes already accepted; "+
			"writing from there would leave a gap the guest can never fill", ErrBadStdinOffset, o, l.accepted)}
	}

	// suffix is the part of this request the pipe does NOT have.
	//
	// `o` is a STREAM position (the SDK advances it by bytesWritten,
	// command.js:317), while `data` is a fresh buffer whose first byte lands at
	// o. So the duplicate prefix is exactly (accepted - o) bytes of the buffer
	// when o is behind the total, and there is none otherwise. A buffer shorter
	// than that prefix has nothing new left, which the clamp below makes empty.
	skip := 0
	if o < l.accepted {
		skip = l.accepted - o
	}
	if skip > len(data) {
		skip = len(data)
	}
	suffix := data[skip:]

	// A CLOSED or POISONED pipe refuses anything that would WRITE. The test is
	// on the bytes that are still missing, not on the request's length: a resend
	// that is entirely already accepted has nothing to deliver, so it is a 200
	// with the total (that is the resend the SDK makes after a dropped
	// connection, api-client.js:445-450 — a pipe that took everything and then
	// froze did not refuse the data).
	//
	// The probe and the close are NOT writes: the SDK asks for the total before
	// it decides anything (command.js:350-358) and closes with it (:341-347), so
	// both are answered even on a pipe that is done.
	if len(suffix) > 0 && (l.closed || l.poisoned) {
		return stdinPlan{err: ErrStdinUnavailable}
	}

	return stdinPlan{
		data: suffix,
		// close is only acted on when the pipe is not already closed: CloseStdin
		// is not idempotent at the guest, and the route's repeatability comes
		// from not calling it twice.
		close: close && !l.closed,
		// send is false when there is no suffix: an empty WriteStdin is a
		// GUEST-SIDE CLOSE (rpc.rs:739-761), the exact opposite of "nothing to
		// do" — and it is what makes an exact resend free.
		send: len(suffix) > 0,
	}
}

// commit records n bytes the guest accepted.
func (l *stdinLedger) commit(n int) {
	if n <= 0 {
		return
	}
	l.accepted += n
}

// markClosed records that CloseStdin was requested or performed. It is
// idempotent, which is what makes {close:true} repeatable.
func (l *stdinLedger) markClosed() { l.closed = true }

// markPoisoned records that the pipe can no longer be trusted: a short write or
// a channel failure left a hole.
func (l *stdinLedger) markPoisoned() { l.poisoned = true }

// StdinSnapshot reads the record's stdin state under stdinMu.
func (r *CommandRecord) StdinSnapshot() (accepted int, closed, poisoned bool) {
	r.stdinMu.Lock()
	defer r.stdinMu.Unlock()
	return r.ledger.accepted, r.ledger.closed, r.ledger.poisoned
}

// CommitStdin records n accepted bytes on the record, under stdinMu.
func (r *CommandRecord) CommitStdin(n int) {
	r.stdinMu.Lock()
	defer r.stdinMu.Unlock()
	r.ledger.commit(n)
}

// MarkStdinClosed records the close on the record, under stdinMu.
func (r *CommandRecord) MarkStdinClosed() {
	r.stdinMu.Lock()
	defer r.stdinMu.Unlock()
	r.ledger.markClosed()
}

// PoisonStdin records that the pipe can no longer be trusted, under stdinMu.
func (r *CommandRecord) PoisonStdin() {
	r.stdinMu.Lock()
	defer r.stdinMu.Unlock()
	r.ledger.markPoisoned()
}

// WithStdinOp runs fn while holding the record's per-command stdin operation
// lock, releasing it before returning.
//
// The lock spans the whole request — plan, the guest WriteStdin/CloseStdin
// calls, and the ledger commit/poison/mark-closed — so a second request for the
// same command waits and then re-plans against the updated ledger instead of
// duplicating bytes or issuing a second CloseStdin. A different command's stdin
// is unaffected: the lock is per record.
//
// It takes no other lock itself. Inside fn, PlanStdin/CommitStdin/PoisonStdin/
// MarkStdinClosed/StdinExecID take stdinMu, which stays a leaf: the order is
// stdinOpMu -> stdinMu. Callers must not call StdinHeld (which takes g.mu)
// inside fn; the handler performs that identity check after this returns, so
// eviction's g.mu -> recMu order is never inverted and eviction never waits on
// guest I/O.
func (r *CommandRecord) WithStdinOp(fn func() error) error {
	if !r.stdinOpMu.TryLock() {
		if r.onStdinOpWait != nil {
			r.onStdinOpWait()
		}
		r.stdinOpMu.Lock()
	}
	defer r.stdinOpMu.Unlock()
	return fn()
}

// PlanStdin decides one request against the record's ledger, under stdinMu, and
// releases the lock before returning. The caller holds stdinOpMu (WithStdinOp)
// across the whole request; stdinMu is never held across a guest call.
func (r *CommandRecord) PlanStdin(offset *int, data []byte, close bool) StdinPlan {
	r.stdinMu.Lock()
	defer r.stdinMu.Unlock()
	p := r.ledger.plan(offset, data, close)
	return StdinPlan{Data: p.data, Close: p.close, Send: p.send, Err: p.err}
}

// StdinExecID reads the guest key a write must be addressed with, under stdinMu.
func (r *CommandRecord) StdinExecID() string {
	r.stdinMu.Lock()
	defer r.stdinMu.Unlock()
	return r.execID
}

// StdinPlan is the exported form of what one stdin request should do to the
// guest. The adapter reads it and performs the RPCs; nothing about the decision
// is left to the adapter, which is what keeps the ledger the single authority on
// offsets.
type StdinPlan struct {
	// Data is the portion of the request the pipe does not already have.
	Data []byte
	// Close is whether CloseStdin must run after Data.
	Close bool
	// Send is whether WriteStdin must run. It is false for a probe, an exact
	// resend, and a close with no data.
	Send bool
	// Err is the client-facing refusal, or nil. It wraps ErrBadStdinOffset or
	// is ErrStdinUnavailable.
	Err error
}
