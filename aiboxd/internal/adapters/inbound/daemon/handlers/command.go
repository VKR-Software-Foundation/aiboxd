package handlers

import (
	"sort"
	"strconv"
	"sync"

	"aiboxd/internal/adapters/inbound/daemon/dto"
)

// The command route and its two recovery endpoints.
//
// Everything here is derived from the pinned SDK, not from taste:
//
//   - The request body is api-client.js:230-240 (waiting) and :302-310
//     (detached), i.e. capture.jsonl:3 and :5. wait is what selects the media
//     type: its PRESENCE means the client will read NDJSON.
//   - The waiting response is metadata record, zero or more {stream,data}
//     records, one finish record — in that order, because the SDK reads line 1
//     as CommandResponse (api-client.js:256-258) and rejects a null exit code
//     there, and reads the finished record FIRST as a `command` key then falls
//     back to LogLine.parse (api-client.js:272-273).
//   - The detached response is plain JSON: answering NDJSON to it produces
//     "Unexpected non-whitespace character after JSON" (FINDINGS.md §4).
//   - Recovery is GET .../logs then GET .../cmd/{id}?wait=true
//     (api-client.js:278-290), which is why the registry exists at all.

// commandRequest is the POST .../cmd body.
//
// Every field the SDK can send (api-client.js:230-240) is modelled, because
// decodeJSON rejects unknown fields: a field we omitted would turn every command
// into a 400, which is the alarm working as intended.
type commandRequest struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Cwd     string            `json:"cwd"`
	Env     map[string]string `json:"env"`
	Sudo    *bool             `json:"sudo"`
	// Wait is a *bool so "wait was sent" is distinguishable from "wait:false":
	// it is the presence of the key, not its value, that selects the NDJSON
	// form, because the SDK sends wait:true literally.
	Wait *bool `json:"wait"`
	// Logs is modelled and does not change the response: the SDK sends it to
	// request recovery (`if (params.logs) ... getLogsStream`, api-client.js:280).
	// Recovery works for every command here, so the field is accepted and noted
	// rather than acted on.
	Logs        *bool `json:"logs"`
	AttachStdin *bool `json:"attachStdin"`
	Timeout     int64 `json:"timeout"`
}

// lineRef is one message from a reader to the single writer: a chunk, an
// end-of-stream marker, or both (the final chunk of a stream that then closes).
type lineRef struct {
	stream string
	chunk  []byte
	eof    bool
}

// dtoWithExitCode copies the metadata and sets the exit code, so the record's
// own dto (which is the null-exitCode metadata the POST answered with) is never
// mutated.
func dtoWithExitCode(dto dto.CommandDTO, exitCode *int) dto.CommandDTO {
	out := dto
	if exitCode != nil {
		c := *exitCode
		out.ExitCode = &c
	}
	return out
}

// envList flattens a wire env object into the KEY=VALUE form the port takes, in
// sorted key order so two runs of the same request start the same process.
func envList(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

// nonNilArgs makes args an array on the wire rather than null: Command declares
// `args: z.array(z.string())` (validators.js:143), and a null is not an array.
func nonNilArgs(args []string) []string {
	if args == nil {
		return []string{}
	}
	return args
}

// CommandIDs mints command ids.
//
// A mutex-guarded sequence, not a random value: the id is scoped by its sandbox
// (commandKey), and a readable "cmd_1", "cmd_2" makes a log or a bug report
// legible. A sequence cannot collide within this process, which is the only
// lifetime a record has.
type CommandIDs struct {
	mu  sync.Mutex
	seq uint64
}

// NextID returns the next command id.
func (ids *CommandIDs) NextID() string {
	ids.mu.Lock()
	defer ids.mu.Unlock()
	ids.seq++
	return "cmd_" + strconv.FormatUint(ids.seq, 10)
}
