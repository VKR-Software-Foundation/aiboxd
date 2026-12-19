package httpapi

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
// that needs to write is refused with command_stdin_unavailable, which the SDK
// treats as a closed pipe and stops on (pipe-stdin.js:93-97) instead of
// retrying into a corrupt stdin.
//
// # Locking
//
// stdinMu is a SEPARATE mutex from recMu, and that is not a style choice. The
// registry's eviction path takes recMu while holding the registry's mu
// (command_registry.go:164-181: evictLocked -> rec.snapshot), so the existing
// order is g.mu -> recMu. A stdin path that took recMu and then needed g.mu
// would invert it and deadlock. Taking stdinMu instead keeps the ledger off both
// chains: the route locks it alone, never while holding recMu, and never while
// holding g.mu.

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
// A closed or poisoned pipe answers command_stdin_unavailable for a request
// that would WRITE — one carrying bytes the pipe does not already have. A probe,
// a close and a pure resend are still answered with the total: the bytes exist,
// and the SDK asks for the offset before it decides to close (command.js:340,
// 350-358).
func (l stdinLedger) plan(offset *int, data []byte, close bool) stdinPlan {
	// A NEGATIVE offset cannot name a position in a byte stream. It is refused
	// (bad_request) rather than clamped to 0, because clamping would silently
	// resend from the start. Checked first because it is meaningless whatever
	// the pipe's state.
	if offset != nil && *offset < 0 {
		return stdinPlan{err: errorf(CodeBadRequest,
			"stdin offset %d is negative; there is no such position in a byte stream", *offset)}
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
		return stdinPlan{err: errorf(CodeBadRequest,
			"stdin offset %d is past the %d bytes already accepted; writing from there would "+
				"leave a gap the guest can never fill", o, l.accepted)}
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
		return stdinPlan{err: errorf(CodeCommandStdinUnavailable,
			"stdin is no longer accepting input for this command")}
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

// snapshot reads the record's stdin state under stdinMu.
func (r *commandRecord) stdinSnapshot() (accepted int, closed, poisoned bool) {
	r.stdinMu.Lock()
	defer r.stdinMu.Unlock()
	return r.ledger.accepted, r.ledger.closed, r.ledger.poisoned
}

// commitStdin records n accepted bytes on the record, under stdinMu.
func (r *commandRecord) commitStdin(n int) {
	r.stdinMu.Lock()
	defer r.stdinMu.Unlock()
	r.ledger.commit(n)
}

// markStdinClosed records the close on the record, under stdinMu.
func (r *commandRecord) markStdinClosed() {
	r.stdinMu.Lock()
	defer r.stdinMu.Unlock()
	r.ledger.markClosed()
}

// poisonStdin records that the pipe can no longer be trusted, under stdinMu.
func (r *commandRecord) poisonStdin() {
	r.stdinMu.Lock()
	defer r.stdinMu.Unlock()
	r.ledger.markPoisoned()
}

// planStdin decides one request against the record's ledger, under stdinMu, and
// releases the lock before returning: the caller must not hold a record lock
// while it talks to the guest.
func (r *commandRecord) planStdin(offset *int, data []byte, close bool) stdinPlan {
	r.stdinMu.Lock()
	defer r.stdinMu.Unlock()
	return r.ledger.plan(offset, data, close)
}

// stdinExecID reads the guest key a write must be addressed with, under stdinMu.
func (r *commandRecord) stdinExecID() string {
	r.stdinMu.Lock()
	defer r.stdinMu.Unlock()
	return r.execID
}
