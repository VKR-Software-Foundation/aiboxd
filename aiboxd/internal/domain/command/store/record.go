package store

import "sync"

// Failure is why a command has a terminal outcome that is not an exit code, in
// the SDK's in-band error shape (validators.js:168-179):
//
//	const LogError = z.object({
//		stream: z.literal("error"),
//		data: z.object({ code: z.string(), message: z.string() })
//	});
//
// It is NOT the API error envelope {"error":{...}}: api-client.js:273-274 runs
// every stream record through LogLine.parse and throws
// new StreamError(parsed.data.code, parsed.data.message, sessionId) when
// stream === "error", so an envelope would fail that union and the SDK would
// throw a ZodError instead, losing both the code and the message and skipping
// its recovery path.
//
// Code and Message only — no status. Mapping an SDK code to an HTTP status is
// the adapter's table (statusForCode), and this slice has no business deciding
// what a 409 is.
type Failure struct {
	// Code is the SDK's error code string, exactly as the client matches on it.
	Code string
	// Message is the human-readable reason, rendered into the error record.
	Message string
}

// LogLine is one replayable output record: the stream name and its data.
//
// Stream is "stdout"/"stderr" — the SDK's literals, not an enum here, because
// the value is what the wire schema validates and nothing in this slice branches
// on it.
type LogLine struct {
	Stream string
	Data   string
}

// Meta is the immutable metadata a command is recorded with: what the client
// already knows about the process, minus the exit code, which arrives later.
//
// It is a plain value the adapter builds from its own CommandDTO, so the
// registry never sees an HTTP DTO and this package never re-grows the adapter
// the split exists to delete.
type Meta struct {
	// ID is the command id minted by the caller.
	ID string
}

// CommandRecord is one retained command: its replay, its exit code and, when it
// failed, the terminal failure. It is exported because the adapter that renders
// the finish marker and the logs replay holds one; nothing else should.
type CommandRecord struct {
	// dto is immutable after the record is created: the metadata line the
	// client already knows, minus the exit code, which arrives later.
	dto Meta
	// sandboxID is the record's own copy of the registry key's first half. It
	// is immutable, and it is carried HERE rather than at each call site so the
	// post-write eviction check (StdinHeld) cannot be handed the wrong sandbox's
	// key by a caller that already forgot where it found the record.
	sandboxID string

	// recMu guards everything a replay or a finish-marker reader touches. The stream
	// goroutine holds it for one append; a GET holds it for one copy. The lock domain
	// is the record alone, so a slow replay cannot block another sandbox's command.
	recMu     sync.Mutex
	lines     []LogLine
	bytes     int
	truncated bool
	exitCode  *int
	finished  bool
	// failErr is why the command has a terminal outcome that is not an exit
	// code: Wait failed, so the number the finish marker exists to answer will
	// never arrive. It is set ONCE and it is what makes `finished` true, so a
	// command that failed answers its error instead of 409 forever (a 409 is
	// retried by the client until pollTimeout, which is the hang this state
	// removes). A failed record has no exitCode: none was obtained.
	failErr *Failure

	// stdinMu guards the stdin side of this command — the ledger and the guest
	// keys bound to it — and it is DELIBERATELY not recMu.
	//
	// The registry's eviction path holds g.mu and takes recMu through
	// rec.Snapshot (evictLocked, in registry.go), so the established order is
	// g.mu -> recMu. A stdin path that took recMu and then reached for g.mu —
	// which it must, to re-check for eviction after a guest call — would invert
	// that order and deadlock against a concurrent eviction. With its own lock,
	// the stdin path never takes recMu: stdinMu is a leaf inside the per-command
	// operation lock, dropped before g.mu is taken alone for the identity check
	// (the funnel in ledger.go spells this out).
	//
	// The split also keeps the two hot paths off each other: a slow log replay
	// holding recMu cannot stall a stdin write, and stdinMu stays a LEAF lock:
	// it is taken only inside the per-command stdin operation below and is
	// never held across a guest call.
	//
	// stdinOpMu serializes an ENTIRE stdin request for this command — plan, the
	// guest WriteStdin/CloseStdin calls, and the ledger commit/poison/mark-
	// closed — so two concurrent requests cannot both plan the same suffix from
	// the same accepted total, and CloseStdin (not idempotent at the guest) is
	// issued at most once. The lock order is stdinOpMu -> stdinMu.
	//
	// It is never acquired while holding g.mu: the registry's eviction path
	// (registry.go evictLocked) runs under g.mu and takes only recMu through
	// Snapshot, so eviction never waits on a guest call. The route releases
	// stdinOpMu before its post-guest StdinHeld identity check, which takes
	// g.mu alone.
	stdinOpMu sync.Mutex
	// OnStdinOpWait, when non-nil, is called by WithStdinOp immediately before
	// it blocks on a contended stdinOpMu. It must not block. Tests use it to
	// observe contention deterministically instead of polling.
	OnStdinOpWait func()
	stdinMu       sync.Mutex
	// execID and ledger are written ONCE by BindStdin, before any writer can
	// exist (the command is recorded, then bound, then answered), and read
	// under stdinMu afterwards.
	execID string
	ledger stdinLedger
}

// commandKey is the registry's identity for a command. The sandbox id is part of
// the key, not a check afterwards, so a cross-sandbox read cannot exist.
type commandKey struct {
	sandboxID string
	commandID string
}
