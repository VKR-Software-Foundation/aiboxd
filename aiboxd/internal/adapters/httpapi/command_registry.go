package httpapi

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
//   - Commands per sandbox: commandRegistryCap (128). Above it the OLDEST
//     FINISHED record of that sandbox is evicted; a running record is only
//     evicted when nothing finished is left, because its own stream still holds
//     it. The cap is a memory bound, not a promise to keep everything.
//   - Replayable bytes per command: commandLogCapBytes (64 KiB). Once exceeded,
//     later output goes to a live reader but is dropped from the record. The
//     truncation is observable: the finish marker reports it and the replay is
//     short. That is in the contract's spirit — api-client.js:540-554 skips what
//     it already delivered, so a short replay is a normal answer, not an error.
//
// The map key is (sandbox id, command id). Nothing crosses sandboxes: a command
// id minted for one session is a 404 under another.

const (
	// commandRegistryCap is the number of commands retained PER SANDBOX.
	commandRegistryCap = 128
	// commandLogCapBytes is the replayable output retained PER COMMAND. 64 KiB
	// holds a slow reader's backlog without letting a command that writes a
	// gigabyte pin a gigabyte of process memory.
	commandLogCapBytes = 64 << 10
)

// logDTO is the wire {stream,data} record: LogLineBase plus the stream literal
// (validators.js:165-167). data is a STRING, never base64: the validator declares
// z.string() and api-client.js:276 counts it with .length, so base64 would be
// accepted as text and shown encoded to the caller.
type logDTO struct {
	Stream string `json:"stream"`
	Data   string `json:"data"`
}

// logErrorDTO is the in-band terminal error record, in the pinned SDK's exact
// shape (validators.js:168-179):
//
//	const LogError = z.object({
//		stream: z.literal("error"),
//		data: z.object({ code: z.string(), message: z.string() })
//	});
//
// It is NOT the API error envelope {"error":{...}}. api-client.js:273-274 runs
// every stream record through LogLine.parse and throws
// new StreamError(parsed.data.code, parsed.data.message, sessionId) when
// stream === "error"; the envelope fails that union and the SDK throws a ZodError
// instead, losing both the code and the message and skipping its recovery path.
// data is an OBJECT here, unlike logDTO's string.
type logErrorDTO struct {
	Stream string        `json:"stream"`
	Data   logErrorEntry `json:"data"`
}

// logErrorEntry is LogError's data object. Both fields are REQUIRED strings.
type logErrorEntry struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// errorRecord renders an APIError as the SDK's in-band error record.
func errorRecord(apiErr *APIError) logErrorDTO {
	return logErrorDTO{
		Stream: "error",
		Data:   logErrorEntry{Code: apiErr.Err.Code, Message: apiErr.Err.Message},
	}
}

// commandRecord is one command the registry knows about.
//
// recMu guards everything a replay or a finish-marker reader touches. The stream
// goroutine holds it for one append; a GET holds it for one copy. The lock domain
// is the record alone, so a slow replay cannot block another sandbox's command.
type commandRecord struct {
	// dto is immutable after the record is created: the metadata line the
	// client already knows, minus the exit code, which arrives later.
	dto CommandDTO
	// sandboxID is the record's own copy of the registry key's first half. It
	// is immutable, and it is carried HERE rather than at each call site so the
	// post-write eviction check (stdinHeld) cannot be handed the wrong sandbox's
	// key by a caller that already forgot where it found the record.
	sandboxID string

	recMu     sync.Mutex
	lines     []logDTO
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
	failErr *APIError

	// stdinMu guards the stdin side of this command — the ledger and the guest
	// keys bound to it — and it is DELIBERATELY not recMu.
	//
	// The registry's eviction path holds g.mu and takes recMu through
	// rec.snapshot (evictLocked, below), so the established order is
	// g.mu -> recMu. A stdin path that took recMu and then reached for g.mu —
	// which it must, to re-check for eviction after a guest call — would invert
	// that order and deadlock against a concurrent eviction. With its own lock,
	// the stdin path can hold nothing but stdinMu, drop it, and then take g.mu
	// alone (the funnel in cmd_stdin_ledger.go spells this out).
	//
	// The split also keeps the two hot paths off each other: a slow log replay
	// holding recMu cannot stall a stdin write, and a guest call made while the
	// route holds no lock at all is what the route's lock discipline requires.
	stdinMu sync.Mutex
	// execID and ledger are written ONCE by bindStdin, before any writer can
	// exist (the command is recorded, then bound, then answered), and read
	// under stdinMu afterwards.
	execID string
	ledger stdinLedger
}

// appendLog adds one chunk to the replay.
//
// A chunk is recorded as ONE record whatever its internal line structure. The
// guest's chunk boundaries are not line boundaries (ports/exec_stream.go), and
// the SDK's parser splits the BODY on newlines between JSON records, not inside
// a JSON string — so one record whose data contains "\n" parses fine, while
// leaving out the newline AFTER each record would corrupt the stream. Each record
// is therefore marshalled and newline-terminated individually; the data itself is
// not re-framed, because nothing on the wire requires it.
func (r *commandRecord) appendLog(stream, data string) {
	if data == "" {
		return
	}
	r.recMu.Lock()
	defer r.recMu.Unlock()
	if r.bytes+len(data) > commandLogCapBytes {
		// Keep what FITS rather than nothing: a single chunk larger than the
		// cap still has a prefix worth replaying, and a short replay is what the
		// SDK's skip logic already tolerates (api-client.js:540-554).
		room := commandLogCapBytes - r.bytes
		if room > 0 {
			r.lines = append(r.lines, logDTO{Stream: stream, Data: data[:room]})
			r.bytes += room
		}
		r.truncated = true
		return
	}
	r.lines = append(r.lines, logDTO{Stream: stream, Data: data})
	r.bytes += len(data)
}

// finish records the exit code so the finish marker can answer it.
func (r *commandRecord) finish(code int) {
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

// fail records a terminal failure: the exit code could not be obtained, so
// there is no number to answer with and the marker must say WHY instead of
// "not yet".
//
// Only the first failure is kept. A recovery path — the disconnect drain, the
// detached reader — may reach the same failure again, and two descriptions of
// one truncation are not two outcomes.
func (r *commandRecord) fail(err *APIError) {
	r.recMu.Lock()
	defer r.recMu.Unlock()
	if r.finished {
		return
	}
	r.failErr = err
	r.finished = true
}

// failure returns the terminal API error, if the command failed.
func (r *commandRecord) failure() *APIError {
	r.recMu.Lock()
	defer r.recMu.Unlock()
	return r.failErr
}

// snapshot returns the replay, the exit code and whether the command finished.
// The slice is copied so a caller serializes outside the lock while the command
// keeps appending.
func (r *commandRecord) snapshot() (lines []logDTO, exitCode *int, finished bool) {
	r.recMu.Lock()
	defer r.recMu.Unlock()
	lines = make([]logDTO, len(r.lines))
	copy(lines, r.lines)
	if r.exitCode != nil {
		c := *r.exitCode
		exitCode = &c
	}
	return lines, exitCode, r.finished
}

// commandKey is the registry's identity for a command. The sandbox id is part of
// the key, not a check afterwards, so a cross-sandbox read cannot exist.
type commandKey struct {
	sandboxID string
	commandID string
}

// commandRegistry is the in-memory, concurrency-safe store.
type commandRegistry struct {
	mu sync.Mutex
	// order is the per-sandbox insertion order, oldest first, so eviction does
	// not have to sort or scan the whole map.
	order map[string][]string
	m     map[commandKey]*commandRecord
}

func newCommandRegistry() *commandRegistry {
	return &commandRegistry{order: map[string][]string{}, m: map[commandKey]*commandRecord{}}
}

// put records a freshly started command.
func (g *commandRegistry) put(sandboxID string, dto CommandDTO) *commandRecord {
	rec := &commandRecord{dto: dto, sandboxID: sandboxID}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.m[commandKey{sandboxID, dto.ID}] = rec
	g.order[sandboxID] = append(g.order[sandboxID], dto.ID)
	g.evictLocked(sandboxID)
	return rec
}

// get returns the record for one command of one sandbox, or nil.
func (g *commandRegistry) get(sandboxID, commandID string) *commandRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.m[commandKey{sandboxID, commandID}]
}

// bindStdin attaches the GUEST keys of a running command to its record, so a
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
func (g *commandRegistry) bindStdin(rec *commandRecord, execID string) error {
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

// stdinHeld reports whether rec is STILL the record the registry holds under
// its key.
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
func (g *commandRegistry) stdinHeld(rec *commandRecord) bool {
	if rec == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.m[commandKey{rec.sandboxID, rec.dto.ID}] == rec
}

// evictLocked drops the oldest record of sandboxID until the sandbox is within
// commandRegistryCap. A finished record is preferred; a running one is evicted
// only when every record is running. The caller holds g.mu.
func (g *commandRegistry) evictLocked(sandboxID string) {
	ids := g.order[sandboxID]
	for len(ids) > commandRegistryCap {
		victim := -1
		for i, id := range ids {
			if rec := g.m[commandKey{sandboxID, id}]; rec != nil {
				if _, _, finished := rec.snapshot(); finished {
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
