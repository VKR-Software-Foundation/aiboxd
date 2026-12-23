package store

import (
	"fmt"
	"sync"
)

// The command registry: what the finish marker and the logs replay are read
// from.
//
// It exists because the POST handler does not own the command's lifetime. A
// detached command's client was answered before the process finished, and a
// disconnected one stopped reading mid-stream; in both cases the SDK recovers by
// asking the server again (api-client.js:278-290: GET .../logs, then
// GET ...?wait=true). Recovery is only possible if the output and the exit code
// were RECORDED, not merely written to a response body that no longer exists.
//
// Two bounded resources, two policies:
//
//   - Commands per sandbox: RegistryCap (128). Above it the OLDEST FINISHED
//     record of that sandbox is evicted; a running record is only evicted when
//     nothing finished is left, because its own stream still holds it. The cap
//     is a memory bound, not a promise to keep everything.
//   - Replayable bytes per command: LogCapBytes (64 KiB). Once exceeded, later
//     output goes to a live reader but is dropped from the record. The
//     truncation is observable: the finish marker reports it and the replay is
//     short. That is in the contract's spirit — api-client.js:540-554 skips what
//     it already delivered, so a short replay is a normal answer, not an error.
//
// The map key is (sandbox id, command id). Nothing crosses sandboxes: a command
// id minted for one session is a 404 under another.

const (
	// RegistryCap is the number of commands retained PER SANDBOX.
	RegistryCap = 128
	// LogCapBytes is the replayable output retained PER COMMAND. 64 KiB holds a
	// slow reader's backlog without letting a command that writes a gigabyte
	// pin a gigabyte of process memory.
	LogCapBytes = 64 << 10
)

// AppendLog adds one chunk to the replay.
//
// A chunk is recorded as ONE record whatever its internal line structure. The
// guest's chunk boundaries are not line boundaries (ports/exec_stream.go), and the
// SDK's parser splits the BODY on newlines between JSON records, not inside a
// JSON string — so one record whose data contains "\n" parses fine, while
// leaving out the newline AFTER each record would corrupt the stream. Each record
// is therefore marshalled and newline-terminated individually (the adapter's
// job); the data itself is not re-framed, because nothing on the wire requires
// it.
func (r *CommandRecord) AppendLog(stream, data string) {
	if data == "" {
		return
	}
	r.recMu.Lock()
	defer r.recMu.Unlock()
	if r.bytes+len(data) > LogCapBytes {
		// Keep what FITS rather than nothing: a single chunk larger than the
		// cap still has a prefix worth replaying, and a short replay is what the
		// SDK's skip logic already tolerates (api-client.js:540-554).
		room := LogCapBytes - r.bytes
		if room > 0 {
			r.lines = append(r.lines, LogLine{Stream: stream, Data: data[:room]})
			r.bytes += room
		}
		r.truncated = true
		return
	}
	r.lines = append(r.lines, LogLine{Stream: stream, Data: data})
	r.bytes += len(data)
}

// Finish records the exit code so the finish marker can answer it.
func (r *CommandRecord) Finish(code int) {
	r.recMu.Lock()
	defer r.recMu.Unlock()
	if r.failErr != nil {
		// A failed command has no exit code. Whatever arrives afterwards cannot
		// turn into one: the stream that would have carried it is the one that
		// failed.
		return
	}
	c := code
	r.exitCode = &c
	r.finished = true
}

// Fail records a terminal failure: the exit code could not be obtained, so there
// is no number to answer with and the marker must say WHY instead of "not yet".
//
// Only the first failure is kept. A recovery path — the disconnect drain, the
// detached reader — may reach the same failure again, and two descriptions of one
// truncation are not two outcomes.
func (r *CommandRecord) Fail(err *Failure) {
	r.recMu.Lock()
	defer r.recMu.Unlock()
	if r.finished {
		return
	}
	r.failErr = err
	r.finished = true
}

// Failure returns the terminal failure, if the command failed.
func (r *CommandRecord) Failure() *Failure {
	r.recMu.Lock()
	defer r.recMu.Unlock()
	return r.failErr
}

// Snapshot returns the replay, the exit code and whether the command finished.
// The slice is copied so a caller serializes outside the lock while the command
// keeps appending.
func (r *CommandRecord) Snapshot() (lines []LogLine, exitCode *int, finished bool) {
	r.recMu.Lock()
	defer r.recMu.Unlock()
	lines = make([]LogLine, len(r.lines))
	copy(lines, r.lines)
	if r.exitCode != nil {
		c := *r.exitCode
		exitCode = &c
	}
	return lines, exitCode, r.finished
}

// Finished reports whether the command already has a terminal outcome. It is
// the lock-protected question the kill verb asks so a signal is never sent to a
// command whose process is already gone.
func (r *CommandRecord) Finished() bool {
	r.recMu.Lock()
	defer r.recMu.Unlock()
	return r.finished
}

// Truncated reports whether the replay dropped output at the cap. The finish
// marker surfaces it, so the truncation is observable rather than silent.
func (r *CommandRecord) Truncated() bool {
	r.recMu.Lock()
	defer r.recMu.Unlock()
	return r.truncated
}

// CommandRegistry is the in-memory, concurrency-safe store of the commands this
// server has started, per sandbox.
type CommandRegistry struct {
	mu sync.Mutex
	// order is the per-sandbox insertion order, oldest first, so eviction does
	// not have to sort or scan the whole map.
	order map[string][]string
	m     map[commandKey]*CommandRecord
	// onStdinOpWait is copied into every record Put, so a contention observer
	// installed at construction reaches every command started by this registry.
	onStdinOpWait func()
}

// RegistryOption configures a CommandRegistry at construction time.
type RegistryOption func(*CommandRegistry)

// WithStdinOpWait installs an observer invoked immediately before a stdin
// request blocks on a command's per-command operation lock. It must not block.
func WithStdinOpWait(fn func()) RegistryOption {
	return func(g *CommandRegistry) { g.onStdinOpWait = fn }
}

// NewCommandRegistry returns an empty registry.
func NewCommandRegistry(opts ...RegistryOption) *CommandRegistry {
	g := &CommandRegistry{order: map[string][]string{}, m: map[commandKey]*CommandRecord{}}
	for _, opt := range opts {
		opt(g)
	}
	return g
}

// Put records a freshly started command.
func (g *CommandRegistry) Put(sandboxID string, meta Meta) *CommandRecord {
	rec := &CommandRecord{dto: meta, sandboxID: sandboxID}
	g.mu.Lock()
	defer g.mu.Unlock()
	rec.onStdinOpWait = g.onStdinOpWait
	g.m[commandKey{sandboxID, meta.ID}] = rec
	g.order[sandboxID] = append(g.order[sandboxID], meta.ID)
	g.evictLocked(sandboxID)
	return rec
}

// Get returns the record for one command of one sandbox, or nil.
func (g *CommandRegistry) Get(sandboxID, commandID string) *CommandRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.m[commandKey{sandboxID, commandID}]
}

// BindStdin attaches the GUEST keys of a running command to its record, so a
// later stdin request can name the process without the stream that started it.
//
// It is a registry method rather than a field assignment on the record because
// the refusal has to be part of the one operation: two Starts cannot be the same
// command, and a bind that arrives after the ledger has counted bytes would
// attach a different process to a total that was never counted against it. Both
// are refused here; the first binding stands if the second is refused.
//
// It takes only stdinMu. It never takes g.mu, so it cannot participate in the
// g.mu -> recMu order at all.
func (g *CommandRegistry) BindStdin(rec *CommandRecord, execID string) error {
	if rec == nil {
		return fmt.Errorf("bind stdin: no command record")
	}
	if execID == "" {
		return fmt.Errorf("bind stdin: no exec id")
	}
	rec.stdinMu.Lock()
	defer rec.stdinMu.Unlock()
	switch {
	case rec.execID != "":
		return fmt.Errorf("bind stdin: command %q is already bound to exec %q", rec.dto.ID, rec.execID)
	case rec.ledger.accepted > 0 || rec.ledger.closed || rec.ledger.poisoned:
		return fmt.Errorf("bind stdin: command %q has already used its stdin", rec.dto.ID)
	}
	rec.execID = execID
	return nil
}

// StdinHeld reports whether rec is STILL the record the registry holds under its
// key.
//
// It answers eviction rather than racing it: the stdin route takes this decision
// AFTER the guest call, with no record lock held, so a write that was in flight
// when the record aged out is recognised as such — the bytes reached the guest,
// but the client cannot be promised anything about a command this server no
// longer describes.
//
// Identity, not existence: a different record under the same key is NOT the
// record the caller wrote against, and saying otherwise would let two commands
// share one ledger.
//
// It takes g.mu alone. Callers must hold NO record lock when they call it —
// that is the whole reason the ledger has its own mutex.
func (g *CommandRegistry) StdinHeld(rec *CommandRecord) bool {
	if rec == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.m[commandKey{rec.sandboxID, rec.dto.ID}] == rec
}

// evictLocked drops the oldest record of sandboxID until the sandbox is within
// RegistryCap. A finished record is preferred; a running one is evicted only
// when every record is running. The caller holds g.mu.
func (g *CommandRegistry) evictLocked(sandboxID string) {
	ids := g.order[sandboxID]
	for len(ids) > RegistryCap {
		victim := -1
		for i, id := range ids {
			if rec := g.m[commandKey{sandboxID, id}]; rec != nil {
				if _, _, finished := rec.Snapshot(); finished {
					victim = i
					break
				}
			}
		}
		if victim < 0 {
			victim = 0
		}
		delete(g.m, commandKey{sandboxID, ids[victim]})
		ids = append(ids[:victim], ids[victim+1:]...)
	}
	g.order[sandboxID] = ids
}
