package command

// The command verbs: run one to completion (Exec), start one and walk away
// (StartDetached), feed its stdin (Stdin), and replay what it produced (Logs,
// LogsRaw).

// commandRequest is the POST .../cmd body.
//
// Wait is a POINTER for the server's reason: the route selects the NDJSON form
// by the PRESENCE of the key, not its value. Exec sets it to true so the stream
// arrives; StartDetached leaves it NIL so the key is ABSENT and the route
// answers the detached metadata instead. Sending wait:false would receive the
// detached metadata and a stream that never arrives, so neither method sends
// false.
//
// AttachStdin is omitempty because the server models it as a *bool: a caller
// that wants no stdin sends no key, and a caller that wants one sends true.
type commandRequest struct {
	Command     string   `json:"command"`
	Args        []string `json:"args"`
	Cwd         string   `json:"cwd,omitempty"`
	Wait        *bool    `json:"wait,omitempty"`
	AttachStdin bool     `json:"attachStdin,omitempty"`
}

// commandResponse wraps a command.
type commandResponse struct {
	Command Command `json:"command"`
}

// Command is the wire command. ExitCode is a *int because a running command's
// metadata line carries `exitCode:null` — a plain int would read that as 0 and
// a truncated stream would look like success.
type Command struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Args      []string `json:"args"`
	Cwd       string   `json:"cwd"`
	SessionID string   `json:"sessionId"`
	ExitCode  *int     `json:"exitCode"`
	StartedAt int64    `json:"startedAt"`
}

// StdinResult is the POST .../cmd/{id}/stdin answer: the command, and the
// running total of bytes the guest has accepted. BytesWritten is required by the
// SDK and is what the next write's offset is measured from.
type StdinResult struct {
	Command      Command `json:"command"`
	BytesWritten int     `json:"bytesWritten"`
}

// StdinChunkBytes is how much stdin one POST carries. It is bounded by the
// server's per-request limits, not by taste: the body is base64 in one JSON
// string and the daemon decodes it under a request cap, so 512 KiB keeps a
// write well inside it while making a 1 MiB pipe two round trips, not one
// unbounded request.
const StdinChunkBytes = 512 << 10

// StdinOptions modifies Stdin.
type StdinOptions struct {
	// Close sends {offset,close:true} after EOF. It is a field rather than an
	// implicit behaviour because a caller may feed a command in several chunks
	// and must keep the pipe open between them.
	Close bool
	// ChunkSize overrides StdinChunkBytes when > 0.
	ChunkSize int
}

// stdinRequest is the POST .../cmd/{id}/stdin body.
//
// Every field is a POINTER because "absent" is a different request from "zero":
// an absent Data is a probe or a close and must not dial the guest, since an
// empty WriteStdin CLOSES stdin at the guest. Data []byte marshals to standard
// base64, which is what Buffer.toString("base64") produces.
type stdinRequest struct {
	Data   *[]byte `json:"data,omitempty"`
	Offset *int    `json:"offset,omitempty"`
	Close  *bool   `json:"close,omitempty"`
}

// logRecord is one {stream,data} line. Data is a STRING on the wire, never
// base64.
type logRecord struct {
	Stream string `json:"stream"`
	Data   string `json:"data"`
}
