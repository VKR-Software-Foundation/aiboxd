// Package daemonclient is the HTTP client for a RUNNING aiboxd: the commands a
// human or a script types in order to drive the daemon's sandboxes.
//
// # Why the wire types are duplicated here
//
// This package deliberately does NOT import internal/adapters/httpapi. Its DTOs
// below are a second, independent copy of the shapes recorded in
// httpapi/dto.go, and that duplication is the point: a client that borrowed the
// server's types would compile happily through a wire change, because the server
// and the client would have changed together. The duplication is what turns "the
// daemon started emitting a different body" into two packages disagreeing instead
// of one package agreeing with itself. internal/daemonclient's tests therefore
// carry hand-written bodies, not the adapter's.
//
// The same reasoning rules out the error codes: the daemon's code strings are
// DATA on the wire (httpapi/errors.go), so they are read from the response, not
// referenced from the server package.
//
// # What it is not
//
// It is not a second configuration chain. The address and the token come from
// the caller — cmd/aiboxd resolves them through the SAME options chain `run`
// uses (flag, AIBOXD_*, config file, token file) — because a client with its own
// chain would be able to disagree with the daemon about which port and which
// credential are in force. New takes both as plain values for that reason.
package daemonclient

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultTimeout is how long one non-streaming request may take. A create boots
// a sandbox, which is the longest of them; a read answers at once. It is not
// applied to Exec, whose stream lives as long as the command does — that is the
// caller's context's business.
const DefaultTimeout = 2 * time.Minute

// --- the wire types, duplicated on purpose --------------------------------
//
// Each one mirrors a type in httpapi/dto.go and httpapi's handlers. The comments
// record WHICH, because those are the facts that go stale silently.

// Sandbox is one sandbox as the wire describes it (httpapi SandboxDTO, dto.go:53).
type Sandbox struct {
	Name             string `json:"name"`
	Persistent       bool   `json:"persistent"`
	CreatedAt        int64  `json:"createdAt"`
	UpdatedAt        int64  `json:"updatedAt"`
	CurrentSessionID string `json:"currentSessionId"`
	// CurrentSnapshotID is the explicit snapshot the sandbox was created from
	// (POST /v3/sandboxes `source`) or captured into. It is ABSENT on a sandbox
	// whose disk was never snapshotted, so it stays omitempty and a later delete
	// has to check it rather than name "".
	CurrentSnapshotID string `json:"currentSnapshotId,omitempty"`
	Status            string `json:"status"`

	// Session is the CURRENT session's optional snapshot fields. It is NOT a
	// wire field of the sandbox: httpapi answers a sandbox read as
	// SandboxAndSessionResponse — `{"sandbox": {...}, "session": {...},
	// "routes": []}` (dto.go:38-43) — with the session a SIBLING, so the client
	// fills this from that sibling after decoding (attachSession) and Get, Create
	// and Resume each call it. The tag is "-" on purpose: a decode into this
	// field would read a key the daemon never sends, and the body a fixture
	// invented would look right while the real `get` printed nothing.
	//
	// List does not attach one, because its DTO (dto.go:237) carries no session;
	// there the zero value is the honest answer. The zero value also means "the
	// daemon reported none" for a running session, whose body omits the fields.
	Session SandboxSession `json:"-"`
}

// attachSession copies the optional snapshot fields of a sandbox read's SIBLING
// session onto the sandbox, which is the only place they are carried.
//
// It takes the whole Session rather than the four values because that is what
// the response decodes into; the direction is one-way (Session → SandboxSession)
// so the sandbox's value can never be mistaken for a wire field of its own.
func attachSession(sb *Sandbox, sess Session) {
	sb.Session = SandboxSession{
		StopReason:       sess.StopReason,
		StoppedAt:        sess.StoppedAt,
		SourceSnapshotID: sess.SourceSnapshotID,
		SnapshottedAt:    sess.SnapshottedAt,
	}
}

// SandboxSession is the session half of a sandbox read: exactly the optional
// snapshot fields, so a caller can ask "did the daemon report a stop" without
// a second copy of Session's required fields that a sandbox body does not
// carry.
type SandboxSession struct {
	StopReason       string `json:"stopReason,omitempty"`
	StoppedAt        *int64 `json:"stoppedAt,omitempty"`
	SourceSnapshotID string `json:"sourceSnapshotId,omitempty"`
	SnapshottedAt    *int64 `json:"snapshottedAt,omitempty"`
}

// sessionSnapshot is the optional snapshot half of a session: the fields the
// daemon omits until they apply.
//
// The timestamps are POINTERS because 0 is a legal millisecond value — a plain
// int64 would read "never stopped" and "stopped at the epoch" as the same
// thing.
//
//	StopReason       "snapshot" when the stop preserved the disk, "" otherwise
//	StoppedAt        when the session ended, ms since the epoch
//	SourceSnapshotID the snapshot this session was booted FROM
//	SnapshottedAt    when an explicit snapshot was taken of this session
type sessionSnapshot struct {
	StopReason       string `json:"stopReason,omitempty"`
	StoppedAt        *int64 `json:"stoppedAt,omitempty"`
	SourceSnapshotID string `json:"sourceSnapshotId,omitempty"`
	SnapshottedAt    *int64 `json:"snapshottedAt,omitempty"`
}

// Session is one session as the wire describes it (httpapi SessionDTO).
type Session struct {
	ID          string `json:"id"`
	Memory      int64  `json:"memory"`
	VCPUs       int    `json:"vcpus"`
	Region      string `json:"region"`
	Timeout     int64  `json:"timeout"`
	Status      string `json:"status"`
	RequestedAt int64  `json:"requestedAt"`
	CreatedAt   int64  `json:"createdAt"`
	Cwd         string `json:"cwd"`
	UpdatedAt   int64  `json:"updatedAt"`

	// The explicit-snapshot fields; see sessionSnapshot.
	sessionSnapshot
}

// Snapshot is one explicit snapshot as the wire describes it (httpapi
// SnapshotDTO, which mirrors the SDK's validator: id, sourceSessionId, region,
// status, sizeBytes, createdAt and updatedAt are REQUIRED; the rest are not).
//
// Times are int64 MILLISECONDS, like every other time on this wire. ExpiresAt is
// a pointer for Session's reason: 0 is a real timestamp, so its absence needs
// its own spelling.
type Snapshot struct {
	ID              string   `json:"id"`
	SourceSessionID string   `json:"sourceSessionId"`
	Region          string   `json:"region"`
	Status          string   `json:"status"`
	SizeBytes       int64    `json:"sizeBytes"`
	CreatedAt       int64    `json:"createdAt"`
	UpdatedAt       int64    `json:"updatedAt"`
	Regions         []string `json:"regions,omitempty"`
	ExpiresAt       *int64   `json:"expiresAt,omitempty"`
	LastUsedAt      *int64   `json:"lastUsedAt,omitempty"`
	CreationMethod  string   `json:"creationMethod,omitempty"`
	ParentID        string   `json:"parentId,omitempty"`
}

// CreateRequest is the POST /v3/sandboxes body. Its field names are the
// server's createRequest (httpapi/handlers_sandbox.go:52), whose decoder REJECTS
// unknown fields: an extra key here would turn every create into a 400.
//
// ProjectID is required by the route (handlers_sandbox.go:87) but means nothing
// to this backend, so the CLI supplies the same placeholder default it sends for
// every sandbox and the field stays settable for a caller that has a real one.
//
// Image and Source are ALTERNATIVE sources and the route refuses both together
// (handlers_sandbox.go: req.Image beside req.Source). Both are omitempty because
// an image create must not send an empty `source:{}` and a snapshot create must
// not send an empty `image` — the route's "image is required" check is on the
// string, not on the key, but the pair check is on presence, so an empty object
// would be read as a second source.
type CreateRequest struct {
	ProjectID string        `json:"projectId"`
	Image     string        `json:"image,omitempty"`
	Source    *CreateSource `json:"source,omitempty"`
}

// CreateSource is the wire `source` of a create: what the new sandbox's writable
// disk is copied from. Only a snapshot is modelled, because it is the only kind
// this backend serves; Type is carried so the daemon can refuse anything else
// with its own message rather than the client guessing.
type CreateSource struct {
	Type       string `json:"type"`
	SnapshotID string `json:"snapshotId"`
}

// sandboxResponse is the body POST /v3/sandboxes and GET /v2/sandboxes/{name}
// both answer (httpapi CreateSandboxResponse / SandboxAndSessionResponse): the
// sandbox under "sandbox" and the current session under "session", as SIBLINGS.
// A missing unwrap is the bug this type exists to make impossible — a flat
// decode yields an EMPTY name rather than a compile error — and the sibling is
// why Get, Create and Resume call attachSession: Session is not reachable
// through the sandbox value.
type sandboxResponse struct {
	Sandbox Sandbox `json:"sandbox"`
	Session Session `json:"session"`
}

// sandboxListResponse is GET /v2/sandboxes (httpapi SandboxListResponse).
type sandboxListResponse struct {
	Sandboxes []Sandbox `json:"sandboxes"`
}

// sessionResponse is POST .../stop and .../snapshot (httpapi SessionResponse).
//
// The stop route answers session only today, but a response MAY carry the
// sandbox and the snapshot (the SDK's StopSessionResponse models both as
// optional), so they are decoded as pointers: absent is nil, never a zero
// record a caller could print as an empty id.
type sessionResponse struct {
	Session  Session   `json:"session"`
	Sandbox  *Sandbox  `json:"sandbox,omitempty"`
	Snapshot *Snapshot `json:"snapshot,omitempty"`
}

// StopResult is what a stop actually produced: the session, plus the sandbox and
// snapshot when the response carried them.
type StopResult struct {
	Session  Session
	Sandbox  *Sandbox
	Snapshot *Snapshot
}

// snapshotResponse is GET /v2/sandboxes/snapshots/{id}, POST
// /v2/sandboxes/sessions/{id}/snapshot and DELETE
// /v2/sandboxes/snapshots/{id} (httpapi SnapshotResponse / the create and
// delete routes): the snapshot nested under "snapshot".
//
// The create route ALSO answers the session (CreateSnapshotResponse), which is
// why snapshotSessionResponse below has both keys: the session is what a caller
// reports the stop with, and a route that stopped a session and called it a
// success without saying which epoch ended would hide the stop from a script.
type snapshotResponse struct {
	Snapshot *Snapshot `json:"snapshot"`
}

// snapshotSessionResponse is POST .../snapshot's body: the snapshot and the
// session the stop produced.
type snapshotSessionResponse struct {
	Snapshot Snapshot `json:"snapshot"`
	Session  Session  `json:"session"`
}

// snapshotsResponse is GET /v2/sandboxes/snapshots (httpapi SnapshotsResponse):
// the array plus a cursor. The pagination is decoded rather than skipped so a
// body that lost its array is still an empty list and not a parse error, but
// this backend answers one page and ListSnapshots does not follow the cursor.
type snapshotsResponse struct {
	Snapshots  []Snapshot `json:"snapshots"`
	Pagination struct {
		Count int     `json:"count"`
		Next  *string `json:"next"`
	} `json:"pagination"`
}

// resumeResponse is GET ?resume=true (httpapi SandboxAndSessionResponse with
// Resumed set). Resumed is a POINTER because the daemon OMITS the key on a
// plain GET: present-and-false is "asked, nothing booted", absent is "never
// asked", and this call only ever asks.
type resumeResponse struct {
	Sandbox Sandbox `json:"sandbox"`
	Session Session `json:"session"`
	Resumed *bool   `json:"resumed"`
}

// commandRequest is the POST .../cmd body (httpapi/handlers_command.go:39).
//
// Wait is a POINTER for the server's reason: the route selects the NDJSON form
// by the PRESENCE of the key, not its value (handlers_command.go:45-48, 150). Exec
// sets it to true so the stream arrives; StartDetached leaves it NIL so the key is
// ABSENT and the route answers the detached metadata instead. Sending wait:false
// would receive the detached metadata and a stream that never arrives, so neither
// method sends false.
//
// AttachStdin is omitempty because the server models it as a *bool
// (handlers_command.go:54): a caller that wants no stdin sends no key, and a
// caller that wants one sends true.
type commandRequest struct {
	Command     string   `json:"command"`
	Args        []string `json:"args"`
	Cwd         string   `json:"cwd,omitempty"`
	Wait        *bool    `json:"wait,omitempty"`
	AttachStdin bool     `json:"attachStdin,omitempty"`
}

// commandResponse wraps a command (httpapi CommandResponse).
type commandResponse struct {
	Command Command `json:"command"`
}

// Command is the wire command (httpapi CommandDTO). ExitCode is a *int because
// a running command's metadata line carries `exitCode:null`
// (validators.js:146) — a plain int would read that as 0 and a truncated stream
// would look like success.
type Command struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Args      []string `json:"args"`
	Cwd       string   `json:"cwd"`
	SessionID string   `json:"sessionId"`
	ExitCode  *int     `json:"exitCode"`
	StartedAt int64    `json:"startedAt"`
}

// StdinResult is the POST .../cmd/{id}/stdin answer (httpapi
// CommandStdinResponse, dto.go:112-115): the command, and the running total of
// bytes the guest has accepted. BytesWritten is required by the SDK
// (command.js:357) and is what the next write's offset is measured from.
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

// File is one entry of a WriteFiles upload: its name relative to the base
// directory, its mode, and its content. It maps to one tar.TypeReg header, which
// is what the route's readTarGz decodes (handlers_fs.go:491-514).
type File struct {
	Name    string
	Mode    int64
	Content []byte
}

// stdinRequest is the POST .../cmd/{id}/stdin body (httpapi
// commandStdinRequest, dto.go:146-150).
//
// Every field is a POINTER because "absent" is a different request from "zero":
// an absent Data is a probe or a close and must not dial the guest, since an
// empty WriteStdin CLOSES stdin at the guest (rpc.rs:739-761). Data []byte
// marshals to standard base64, which is what Buffer.toString("base64") produces.
type stdinRequest struct {
	Data   *[]byte `json:"data,omitempty"`
	Offset *int    `json:"offset,omitempty"`
	Close  *bool   `json:"close,omitempty"`
}

// fsPathRequest is the {path, cwd} body the fs/read and fs/mkdir routes take
// (httpapi fsPathRequest, handlers_fs_read_mkdir.go:51-54). Cwd is omitempty so
// a caller with an absolute path sends no key, which is the call the SDK itself
// makes for readFile/mkdir.
type fsPathRequest struct {
	Path string `json:"path"`
	Cwd  string `json:"cwd,omitempty"`
}

// logRecord is one {stream,data} line (httpapi command_registry.go:46-49). Data
// is a STRING on the wire, never base64.
type logRecord struct {
	Stream string `json:"stream"`
	Data   string `json:"data"`
}

// errorEnvelope is the daemon's one error body (httpapi errors.go:33): nested
// under "error". A flat {code,message} would decode as empty and lose both.
type errorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// errorEntry is the {code,message} object two places on the wire carry: the
// daemon's terminal stream record (validators.js:170-173, LogError.data) and the
// older {"error":{...}} envelope's body. It is used through a pointer so an
// absent key decodes to nil rather than the zero struct, or every log line's
// string data would be "an error".
type errorEntry struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// --- errors -----------------------------------------------------------------

// Error is a failure the daemon reported, or one this client inferred from a
// status it could not read a body from.
//
// Code is the daemon's stable string (such as "sandbox_capacity_exhausted"),
// which is what a caller branches on and what a CLI prints. It is never "": a
// non-envelope body makes it "http_<status>", so an operator always has
// something to match on and never mistakes "no code" for "success".
type Error struct {
	// Status is the HTTP status the daemon answered with.
	Status int
	// Code is the daemon's error code, or "http_<status>" when the body was not
	// the daemon's envelope at all.
	Code string
	// Message is the daemon's message, or a description of the unreadable body.
	Message string
}

// Error renders as `code: message` so a CLI can print it directly.
func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Is lets errors.Is(err, &Error{Code: "sandbox_not_found"}) match on the CODE
// alone. It exists so callers — and this package's own verbs — can single out one
// refusal without importing the status mapping. Matching by code rather than by a
// predicate per code keeps the daemon's vocabulary in exactly one place.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	if !ok {
		return false
	}
	return t.Code != "" && t.Code == e.Code
}

// Codes this client itself can recognise. Only the ones a VERB acts on are
// named: the rest are reported through Error.Code unchanged, which is the whole
// design — the daemon owns the vocabulary.
const (
	// CodeUnauthorized is what a request with the wrong (or no accepted)
	// credential gets. The CLI wraps this one with the chain it tried.
	CodeUnauthorized = "unauthorized"
	// CodeSandboxNotFound is the 404 for an unknown sandbox name.
	CodeSandboxNotFound = "sandbox_not_found"
	// CodeSandboxStopped is the 410 the session routes answer for a sandbox whose
	// guest is gone. It is the SDK's withResume signal, and the one code `exec`
	// auto-resumes on — see cmd/aiboxd/daemonverbs.go resumeIfStopped.
	CodeSandboxStopped = "sandbox_stopped"
	// CodeCommandNotFinished is the 409 the finish marker answers while the
	// command still runs. It is the one code the poll loop RETRIES.
	CodeCommandNotFinished = "command_not_finished"
	// CodeSnapshotNotFound is the 410 a snapshot-scoped route answers for a
	// missing or already-deleted snapshot. It shares its STATUS with
	// CodeSandboxStopped, which is why a caller must branch on the code: reading
	// the 410 alone would tell an operator to resume a snapshot.
	CodeSnapshotNotFound = "snapshot_not_found"
)

// --- the client -------------------------------------------------------------

// Client speaks to one daemon.
//
// The fields are settable only through New, plus the two documented seams used
// by the poll loop, so a caller cannot half-configure one.
type Client struct {
	base     string
	token    string
	http     *http.Client
	timeout  time.Duration
	interval time.Duration
}

// pollInterval is the OPTION-pattern field below; it is unexported and set by
// tests in the same package.
//
// pollTimeout bounds how long Exec waits for the exit code after the POST's
// stream has ended without one. A command that cannot finish within it is an
// ERROR, never a fake 0.
const pollTimeout = 5 * time.Minute

// New returns a client for the daemon at base ("host:port" or a URL) presenting
// token on every request.
//
// base is accepted with or without a scheme and with or without a path: an
// operator writes what `-http` holds (`127.0.0.1:8081`), and the daemon prints
// `http://...`. Both mean one thing, so both are accepted rather than refused
// with a lecture about schemes.
func New(base, token string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{}
	}
	return &Client{
		base:     normalizeBase(base),
		token:    token,
		http:     hc,
		timeout:  DefaultTimeout,
		interval: 100 * time.Millisecond,
	}
}

// normalizeBase turns what an operator types into a URL prefix with no trailing
// slash. An empty base is returned as "" so the caller can report it as missing
// rather than dial "http://".
func normalizeBase(base string) string {
	b := strings.TrimSpace(base)
	if b == "" {
		return ""
	}
	if !strings.Contains(b, "://") {
		// A bare host:port is the daemon's own -http spelling. A bare "/path" is
		// not a daemon address, and net/url below will report it as one meaning
		// nothing rather than silently dialling this host.
		b = "http://" + b
	}
	return strings.TrimRight(b, "/")
}

// --- requests ---------------------------------------------------------------

// do performs one request and returns the response for the caller to read.
//
// The caller must close the body. A non-2xx is turned into *Error HERE, so no
// verb can accidentally treat a 4xx/5xx body as the answer — the "a non-2xx must
// never be reported as success" rule is one function rather than a convention at
// five call sites.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	if c.base == "" {
		return errors.New("no daemon address")
	}
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode the %s request: %w", path, err)
		}
		rdr = bytes.NewReader(b)
	}
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return fmt.Errorf("build the %s request: %w", method, err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// The daemon accepts the credential in this header and nowhere else
	// (httpapi/auth.go).
	req.Header.Set("Authorization", "Bearer "+c.token)

	httpc := *c.http
	if httpc.Timeout == 0 {
		httpc.Timeout = c.timeout
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, u, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return readAPIError(resp)
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode the %s response: %w", path, err)
	}
	return nil
}

// readAPIError turns a non-2xx response into *Error, preferring the daemon's own
// code and message and falling back to the status when the body is not the
// envelope.
func readAPIError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var env errorEnvelope
	if err := json.Unmarshal(raw, &env); err == nil && env.Error.Code != "" {
		return &Error{Status: resp.StatusCode, Code: env.Error.Code, Message: env.Error.Message}
	}
	msg := strings.TrimSpace(string(raw))
	if msg == "" {
		msg = resp.Status
	}
	return &Error{Status: resp.StatusCode, Code: fmt.Sprintf("http_%d", resp.StatusCode), Message: msg}
}

// --- the methods ------------------------------------------------------------

// Create starts one sandbox and returns it, with the sandbox read's sibling
// session merged onto it (see Sandbox.Session).
func (c *Client) Create(ctx context.Context, req CreateRequest) (Sandbox, error) {
	var out sandboxResponse
	if err := c.do(ctx, http.MethodPost, "/v3/sandboxes", nil, req, &out); err != nil {
		return Sandbox{}, err
	}
	sb := out.Sandbox
	attachSession(&sb, out.Session)
	return sb, nil
}

// List returns every sandbox the daemon holds.
func (c *Client) List(ctx context.Context) ([]Sandbox, error) {
	var out sandboxListResponse
	if err := c.do(ctx, http.MethodGet, "/v2/sandboxes", nil, nil, &out); err != nil {
		return nil, err
	}
	return out.Sandboxes, nil
}

// Get returns one sandbox by name. An unknown name is *Error with
// CodeSandboxNotFound.
//
// The returned sandbox carries its current session's snapshot fields (see
// Sandbox.Session), which is what makes `get` able to report a stop.
func (c *Client) Get(ctx context.Context, name string) (Sandbox, error) {
	var out sandboxResponse
	path := "/v2/sandboxes/" + url.PathEscape(name)
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return Sandbox{}, err
	}
	sb := out.Sandbox
	attachSession(&sb, out.Session)
	return sb, nil
}

// Stop stops the session's sandbox and returns the session the daemon answered
// with. Stopping twice is not an error (the route is idempotent).
//
// It takes a SESSION id, because the route does (httpapi/handlers_sandbox.go: by
// path). Callers holding a name read the current session from Get first.
func (c *Client) Stop(ctx context.Context, sessionID string) (Session, error) {
	res, err := c.StopResult(ctx, sessionID)
	if err != nil {
		return Session{}, err
	}
	return res.Session, nil
}

// StopResult stops the session and returns everything the response carried: the
// session, and the sandbox and snapshot when the daemon sends them.
//
// It exists beside Stop because the snapshot fields (stopReason, snapshottedAt)
// live on the SESSION and a caller that only wanted "it stopped" should not have
// to know about the optional halves. A plain stop has Snapshot == nil.
func (c *Client) StopResult(ctx context.Context, sessionID string) (StopResult, error) {
	var out sessionResponse
	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/stop"
	if err := c.do(ctx, http.MethodPost, path, nil, nil, &out); err != nil {
		return StopResult{}, err
	}
	return StopResult{Session: out.Session, Sandbox: out.Sandbox, Snapshot: out.Snapshot}, nil
}

// --- snapshots --------------------------------------------------------------

// Snapshot captures the session's disk as an explicit snapshot and returns it
// with the session the stop left behind.
//
// expiration is the retention in MILLISECONDS, or nil for "no deadline". The
// body is `{expiration}` when one is given and EMPTY otherwise, which is the
// SDK's own choice (session.js:569-582): a nil expiration must not be sent as 0,
// because 0 is a deadline at the epoch rather than the absence of one.
//
// The route stops the session, so a stale id is the same 410 sandbox_stopped a
// command gets, and a caller decides about resuming from that pair.
func (c *Client) Snapshot(ctx context.Context, sessionID string, expiration *int64) (Snapshot, Session, error) {
	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/snapshot"
	var body any
	if expiration != nil {
		body = struct {
			Expiration int64 `json:"expiration"`
		}{Expiration: *expiration}
	}
	var out snapshotSessionResponse
	if err := c.do(ctx, http.MethodPost, path, nil, body, &out); err != nil {
		return Snapshot{}, Session{}, err
	}
	return out.Snapshot, out.Session, nil
}

// GetSnapshot returns one snapshot by id. A missing or deleted one is *Error with
// CodeSnapshotNotFound (see readAPIError).
func (c *Client) GetSnapshot(ctx context.Context, snapshotID string) (Snapshot, error) {
	var out snapshotResponse
	path := "/v2/sandboxes/snapshots/" + url.PathEscape(snapshotID)
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return Snapshot{}, err
	}
	if out.Snapshot == nil {
		return Snapshot{}, fmt.Errorf("GET %s answered without a snapshot", path)
	}
	return *out.Snapshot, nil
}

// ListSnapshots returns every snapshot the daemon holds.
//
// It does NOT follow pagination.next: this backend answers one page, and a loop
// that followed a cursor a server never advances would spin. A daemon that
// paginates will need a caller that loops on the cursor, which is why the struct
// decodes it.
func (c *Client) ListSnapshots(ctx context.Context) ([]Snapshot, error) {
	var out snapshotsResponse
	if err := c.do(ctx, http.MethodGet, "/v2/sandboxes/snapshots", nil, nil, &out); err != nil {
		return nil, err
	}
	return out.Snapshots, nil
}

// DeleteSnapshot deletes one snapshot and returns the record as the route
// reports it (status "deleted"). A second delete of the same id is the 410
// snapshot_not_found.
func (c *Client) DeleteSnapshot(ctx context.Context, snapshotID string) (Snapshot, error) {
	var out snapshotResponse
	path := "/v2/sandboxes/snapshots/" + url.PathEscape(snapshotID)
	if err := c.do(ctx, http.MethodDelete, path, nil, nil, &out); err != nil {
		return Snapshot{}, err
	}
	if out.Snapshot == nil {
		return Snapshot{}, fmt.Errorf("DELETE %s answered without a snapshot", path)
	}
	return *out.Snapshot, nil
}

// Resume boots a NEW session epoch for a stopped sandbox and returns the sandbox
// (whose CurrentSessionID is the new boot's) and whether anything was booted.
//
// resumed is false when the sandbox was already running: the daemon answers 200
// with the unchanged body and no "resumed" key, which is the SDK's "someone
// already dealt with the 410 I was answering" case. It is NOT an error — a
// caller that treated it as one could not make `start` idempotent.
//
// A refusal is *Error with the daemon's Status and Code. Callers decide whether
// to retry from that pair: 409 sandbox_not_resumable (the disk is gone) and 404
// sandbox_not_found are answers, while 422 sandbox_stopping and
// sandbox_snapshotting are transient. This method does NOT retry; the one
// automatic retry is `exec`'s, and it is bounded to a single attempt.
func (c *Client) Resume(ctx context.Context, name string) (Sandbox, bool, error) {
	var out resumeResponse
	path := "/v2/sandboxes/" + url.PathEscape(name)
	q := url.Values{"resume": []string{"true"}}
	if err := c.do(ctx, http.MethodGet, path, q, nil, &out); err != nil {
		return Sandbox{}, false, err
	}
	resumed := out.Resumed != nil && *out.Resumed
	sb := out.Sandbox
	attachSession(&sb, out.Session)
	return sb, resumed, nil
}

// Exec runs argv in the session, forwarding its output to stdout and stderr as
// it arrives, and returns the command's exit code.
//
// # The protocol, and why it is two steps
//
// The command route answers its WAITING form as newline-delimited JSON
// (httpapi/handlers_command.go:159-325) only when the request carries `wait`
// (handlers_command.go:150): the presence of the key is what selects it. Without
// it the route answers the DETACHED metadata and streams nothing to this client.
//
// The stream's records are: the metadata (exitCode null), zero or more
// {stream,data} records, then the finish record (exitCode a number). A stream
// that ends without the finish record is TRUNCATED — the daemon detached it,
// the connection dropped, or the server died — and the finish marker
// GET .../cmd/{id}?wait=true is asked for the number instead
// (api-client.js:278-290 is the SDK's recovery path, which the daemon serves from
// its command registry). While the command still runs the marker answers
// 409 command_not_finished, which is retried rather than reported.
//
// # Output is written as it arrives
//
// Each {stream,data} record is written to its writer at the moment it is read,
// not collected and written at the end. A user watching `aiboxd exec` must see
// the command's output while it runs — that is the whole difference between this
// and reading the result afterwards.
//
// # The exit code is the command's, never invented
//
// The returned code is the finish record's number (or the marker's). When it
// cannot be obtained within pollTimeout, the result is an error and -1: a
// caller must not be able to mistake "unknown" for a command that succeeded.
func (c *Client) Exec(ctx context.Context, sessionID string, argv []string, stdout, stderr io.Writer) (int, error) {
	if len(argv) == 0 {
		return -1, errors.New("no command to run")
	}
	wait := true
	req := commandRequest{
		Command: argv[0],
		Args:    argv[1:],
		Wait:    &wait,
	}

	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/cmd"
	body, err := json.Marshal(req)
	if err != nil {
		return -1, fmt.Errorf("encode the command request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return -1, fmt.Errorf("build the command request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "application/x-ndjson")
	httpReq.Header.Set("Authorization", "Bearer "+c.token)

	// No client Timeout on this request: the stream lives as long as the command.
	// The caller's ctx is what bounds it, which is the same rule the daemon's own
	// server follows (httpapi/main.go: no WriteTimeout, because a command
	// response stays open).
	httpc := *c.http
	httpc.Timeout = 0
	resp, err := httpc.Do(httpReq)
	if err != nil {
		return -1, fmt.Errorf("POST %s: %w", path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return -1, readAPIError(resp)
	}

	cmdID, code, finished, err := c.consumeStream(resp.Body, stdout, stderr)
	if err != nil {
		return -1, err
	}
	if finished {
		return code, nil
	}
	if cmdID == "" {
		return -1, errors.New("the command stream carried no command id, so its outcome " +
			"cannot be asked for")
	}

	// The recovery path: ask the finish marker. A truncated stream is the SDK's
	// own expected case (api-client.js:278-290), so it is not an error by itself.
	code, err = c.pollFinish(ctx, sessionID, cmdID)
	if err != nil {
		return -1, err
	}
	return code, nil
}

// consumeStream reads the NDJSON stream, writing each {stream,data} record to its
// writer as it arrives, and reports the command id, the exit code when the finish
// record arrived, and whether it did.
func (c *Client) consumeStream(r io.Reader, stdout, stderr io.Writer) (cmdID string, code int, finished bool, err error) {
	sc := bufio.NewScanner(r)
	// The default 64 KiB line limit is a real one: a chunk of guest output is
	// carried inside one JSON string, and a command that writes a large buffer at
	// once exceeds it. Raise it rather than fail a legitimate stream.
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)

	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		// A record is either a command (metadata or finish), a log line, or the
		// daemon's terminal error record. The first two are what the SDK parses
		// (api-client.js:272-274); the third is how this daemon ends a stream
		// whose exit code it could not obtain (a reader failed), in the SDK's own
		// in-band shape: {"stream":"error","data":{"code","message"}}. The SDK
		// throws it as StreamError (api-client.js:274), so this client does the
		// same AT ONCE: the stream has already named the failure, and falling
		// through to the finish marker would spin on 409 until pollTimeout and
		// report a 5-minute "outcome unknown" instead.
		//
		// `Error` also accepts the older {"error":{...}} envelope, so a daemon
		// and client at different versions still agree; the daemon emits only
		// the SDK shape.
		var probe struct {
			Command *Command        `json:"command"`
			Stream  string          `json:"stream"`
			Data    json.RawMessage `json:"data"`
			Error   *errorEntry     `json:"error"`
		}
		if err := json.Unmarshal(line, &probe); err != nil {
			return "", 0, false, fmt.Errorf("decode a command stream record: %w", err)
		}
		switch {
		case probe.Stream == "error":
			// data is an OBJECT here, but a STRING on a log line, so it is kept
			// raw until stream has told us which it is. Decoding it eagerly would
			// reject every log record as malformed.
			var entry errorEntry
			if err := json.Unmarshal(probe.Data, &entry); err != nil {
				return "", 0, false, fmt.Errorf("decode the stream's error record: %w", err)
			}
			return "", 0, false, &Error{
				Status:  http.StatusInternalServerError,
				Code:    entry.Code,
				Message: entry.Message,
			}
		case probe.Error != nil:
			return "", 0, false, &Error{
				Status:  http.StatusInternalServerError,
				Code:    probe.Error.Code,
				Message: probe.Error.Message,
			}
		case probe.Command != nil:
			if probe.Command.ID != "" {
				cmdID = probe.Command.ID
			}
			if probe.Command.ExitCode != nil {
				code, finished = *probe.Command.ExitCode, true
			}
		case probe.Stream != "":
			var rec logRecord
			if err := json.Unmarshal(line, &rec); err != nil {
				return "", 0, false, fmt.Errorf("decode a log record: %w", err)
			}
			// WRITTEN NOW, not collected: this is the line that makes the output
			// live. Flushing is the writer's business (a terminal is
			// line-buffered; a pipe is unbuffered).
			w := stdout
			if rec.Stream == "stderr" {
				w = stderr
			}
			if w != nil {
				if _, err := io.WriteString(w, rec.Data); err != nil {
					return "", 0, false, fmt.Errorf("write the command's %s: %w", rec.Stream, err)
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		// A stream cut off mid-line is the truncation the marker exists for, so it
		// is not fatal here: whatever id was read is still usable. Only a decode
		// failure above stops the read.
		if !errors.Is(err, io.ErrUnexpectedEOF) {
			return "", 0, false, fmt.Errorf("read the command stream: %w", err)
		}
	}
	return cmdID, code, finished, nil
}

// pollFinish asks the finish marker until the command has a code.
//
// command_not_finished is the ONE code retried: it is the marker's honest "not
// yet" (handlers_command.go:459-464), and it is what a fast command's
// truncation looks like. Every other failure — a 404 for an evicted record, a
// 401, a 500 — means this client cannot learn the outcome, which is an error.
func (c *Client) pollFinish(ctx context.Context, sessionID, cmdID string) (int, error) {
	deadline := time.Now().Add(pollTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/cmd/" + url.PathEscape(cmdID)
	query := url.Values{"wait": []string{"true"}}

	for {
		var out commandResponse
		err := c.do(ctx, http.MethodGet, path, query, nil, &out)
		switch {
		case err == nil:
			if out.Command.ExitCode == nil {
				// A malformed marker: it answered 200 without the number its
				// contract requires. Not retried, because retrying a server that
				// does not implement its own contract only delays the report.
				return -1, fmt.Errorf("command %s finished without an exit code", cmdID)
			}
			return *out.Command.ExitCode, nil
		case errors.Is(err, &Error{Code: CodeCommandNotFinished}):
			// Not yet. Fall through to the wait below.
		default:
			return -1, err
		}

		if !time.Now().Before(deadline) {
			return -1, fmt.Errorf("command %s did not report an exit code within %s; "+
				"its outcome is unknown", cmdID, pollTimeout)
		}
		select {
		case <-ctx.Done():
			return -1, ctx.Err()
		case <-time.After(c.interval):
		}
	}
}

// StartDetached starts argv in the session and returns at once, leaving the
// command running in the daemon. attachStdin asks the daemon to keep the
// command's stdin open so a later Stdin call can write to it.
//
// # Why the body omits wait
//
// The command route selects the DETACHED form by the ABSENCE of `wait`
// (handlers_command.go:150), not by wait:false — so this request leaves the key
// out entirely (commandRequest's pointer stays nil). The answer is the plain-JSON
// CommandResponse the detached branch writes (handlers_command.go:152); the
// daemon's background reader keeps recording the output for a later Logs replay,
// which is what makes the command recoverable rather than abandoned.
func (c *Client) StartDetached(ctx context.Context, sessionID string, argv []string, attachStdin bool) (Command, error) {
	if len(argv) == 0 {
		return Command{}, errors.New("no command to start")
	}
	req := commandRequest{
		Command:     argv[0],
		Args:        argv[1:],
		AttachStdin: attachStdin,
	}
	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/cmd"

	var out commandResponse
	body, err := json.Marshal(req)
	if err != nil {
		return Command{}, fmt.Errorf("encode the command request: %w", err)
	}
	resp, err := c.send(ctx, http.MethodPost, path, body, "application/x-ndjson")
	if err != nil {
		return Command{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return Command{}, readAPIError(resp)
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return Command{}, fmt.Errorf("decode the %s response: %w", path, err)
	}
	return out.Command, nil
}

// Stdin writes r into a command started with attachStdin and, by default, closes
// its stdin at EOF.
//
// # The probe
//
// The first request is `{}`. It is not redundant: it learns the running total of
// bytes the server has already accepted — so a caller resuming an interrupted
// feed starts from the right offset — and it cannot write or close anything,
// because an empty data field would be read at the guest as a CLOSE
// (rpc.rs:739-761, ledger.go:84).
//
// # Offsets
//
// Every write carries an EXPLICIT offset: the stream position the next byte
// belongs at, advanced by the bytesWritten the server reports. An absent offset
// is 0 on the daemon, so a client that dropped it on the second write would
// resend from the start — which the ledger rejects as a gap only when it is past
// the total, and otherwise silently de-duplicates, hiding the bug.
//
// # A short write is a failure, not a lower count
//
// When the server accepts fewer bytes than were sent, the tail is gone from its
// memory and the pipe is POISONED (handlers_stdin.go:121-127). Reporting that as
// a success would tell the caller a stdin was delivered whole when it was not, so
// the call returns an error carrying the total that actually landed, and stops.
//
// # The close
//
// On EOF the client sends `{offset, close:true}` with no data unless Close is
// false. A close with no data is CloseStdin; a close with data is "write then
// close", which at EOF would resend bytes the pipe already has.
func (c *Client) Stdin(ctx context.Context, sessionID, cmdID string, r io.Reader, opts StdinOptions) (StdinResult, error) {
	if r == nil {
		return StdinResult{}, errors.New("no stdin to write")
	}
	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) +
		"/cmd/" + url.PathEscape(cmdID) + "/stdin"

	// The probe: an EMPTY body, which is the one spelling of "nothing to write and
	// nothing to close". A non-empty one here would be the request we are about to
	// make, so the probe is sent alone.
	res, err := c.postStdin(ctx, path, stdinRequest{})
	if err != nil {
		return StdinResult{}, err
	}
	// The probe's answer is the base every later offset is measured from, so a
	// negative one is refused here exactly as on the write path — before it can
	// address the first write at a negative position.
	if res.BytesWritten < 0 {
		return StdinResult{Command: res.Command},
			fmt.Errorf("stdin: the daemon reported bytesWritten %d, which is not a "+
				"stream position", res.BytesWritten)
	}
	offset := res.BytesWritten

	chunk := opts.ChunkSize
	if chunk <= 0 {
		chunk = StdinChunkBytes
	}
	buf := make([]byte, chunk)
	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			data := buf[:n]
			off := offset
			// ASSIGN, do not declare: a `:=` here would shadow the outer res
			// and the -no-close path would then return the PROBE's answer —
			// bytesWritten 0 — instead of the total this stream delivered.
			res, err = c.postStdin(ctx, path, stdinRequest{Data: &data, Offset: &off})
			if err != nil {
				return StdinResult{Command: res.Command, BytesWritten: offset}, err
			}
			// A negative bytesWritten is not a short write to clamp: it is a
			// position no offset can be measured from, and carrying it forward
			// would address the next write at a negative offset — a different
			// request than the one meant. Refuse it before offset moves.
			if res.BytesWritten < 0 {
				return StdinResult{Command: res.Command, BytesWritten: offset},
					fmt.Errorf("stdin: the daemon reported bytesWritten %d, which is not a "+
						"stream position", res.BytesWritten)
			}
			offset = res.BytesWritten
			if res.BytesWritten-off < n {
				// The server took fewer than were sent: the rest is gone and the
				// pipe is poisoned, so a next write would fail anyway. Stop now
				// with the truth rather than advance past a hole.
				return res, fmt.Errorf("stdin: the daemon accepted %d of %d bytes at offset %d; "+
					"the rest cannot be delivered", res.BytesWritten-off, n, off)
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				return StdinResult{Command: res.Command, BytesWritten: offset}, rerr
			}
			break
		}
	}

	if !opts.Close {
		return res, nil
	}
	closeIt := true
	off := offset
	res, err = c.postStdin(ctx, path, stdinRequest{Offset: &off, Close: &closeIt})
	if err != nil {
		return res, err
	}
	return res, nil
}

// postStdin sends one stdin request and decodes the answer.
func (c *Client) postStdin(ctx context.Context, path string, req stdinRequest) (StdinResult, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return StdinResult{}, fmt.Errorf("encode the stdin request: %w", err)
	}
	resp, err := c.send(ctx, http.MethodPost, path, body, "application/json")
	if err != nil {
		return StdinResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return StdinResult{}, readAPIError(resp)
	}
	var out StdinResult
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return StdinResult{}, fmt.Errorf("decode the %s response: %w", path, err)
	}
	return out, nil
}

// Logs replays a command's recorded output, splitting each {stream,data} record
// to stdout or stderr.
//
// The route answers Content-Type application/x-ndjson and a body of PURE log
// records — no command record, because the SDK parses every line as a LogLine
// (api-client.js:543, handlers_command.go:469-498). stream is "stdout" or
// "stderr"; anything else means this client would be guessing, so it is an error
// rather than silently routed to stdout.
//
// This is a finite replay, not a live tail, but it is NOT bounded by the normal
// client timeout: readLogs clears it, because a large recorded log streamed to a
// slow writer could otherwise be cut mid-record. The caller's ctx is the bound —
// pass a deadline when the replay must not outlast something.
func (c *Client) Logs(ctx context.Context, sessionID, cmdID string, stdout, stderr io.Writer) error {
	return c.readLogs(ctx, sessionID, cmdID, func(r io.Reader) error {
		sc := bufio.NewScanner(r)
		// One record's data is a chunk of guest output inside a JSON string; the
		// default 64 KiB line limit is small enough to miss a large write, so it
		// is raised rather than failing a legitimate replay.
		sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
		for sc.Scan() {
			line := bytes.TrimSpace(sc.Bytes())
			if len(line) == 0 {
				continue
			}
			var rec logRecord
			if err := json.Unmarshal(line, &rec); err != nil {
				return fmt.Errorf("decode a log record: %w", err)
			}
			var w io.Writer
			switch rec.Stream {
			case "stdout":
				w = stdout
			case "stderr":
				w = stderr
			default:
				return fmt.Errorf("the replay carries stream %q, which is neither stdout nor "+
					"stderr", rec.Stream)
			}
			if w != nil {
				if _, err := io.WriteString(w, rec.Data); err != nil {
					return fmt.Errorf("write the command's %s: %w", rec.Stream, err)
				}
			}
		}
		if err := sc.Err(); err != nil {
			return fmt.Errorf("read the log replay: %w", err)
		}
		return nil
	})
}

// LogsRaw replays a command's output and copies the body VERBATIM, records and
// all, for a caller that wants the NDJSON itself rather than the decoded streams.
// It is the same route as Logs, so the content type, the auth and the error
// handling are shared.
func (c *Client) LogsRaw(ctx context.Context, sessionID, cmdID string, w io.Writer) error {
	return c.readLogs(ctx, sessionID, cmdID, func(r io.Reader) error {
		if _, err := io.Copy(w, r); err != nil {
			return fmt.Errorf("copy the log replay: %w", err)
		}
		return nil
	})
}

// readLogs performs the GET and hands the body to consume, which is the only
// difference between Logs and LogsRaw.
func (c *Client) readLogs(ctx context.Context, sessionID, cmdID string, consume func(io.Reader) error) error {
	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) +
		"/cmd/" + url.PathEscape(cmdID) + "/logs"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return fmt.Errorf("build the GET request: %w", err)
	}
	req.Header.Set("Accept", "application/x-ndjson")
	req.Header.Set("Authorization", "Bearer "+c.token)

	// No client Timeout: a replay is written by the server and read by this
	// caller, and a slow writer at the far end must not truncate it mid-record.
	// ctx is the bound, the same rule Exec follows.
	httpc := *c.http
	httpc.Timeout = 0
	resp, err := httpc.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return readAPIError(resp)
	}
	return consume(resp.Body)
}

// WriteFiles uploads files into the session under cwd.
//
// # The shape, from the route
//
// The body is gzip(tar) with Content-Type application/gzip, and the base
// directory travels in the `x-cwd` HEADER, not the body: the route requires it
// and refuses a request without one (handlers_fs.go:91-101). Each File becomes one
// tar.TypeReg header with its name (relative to cwd), mode and content, which is
// exactly what readTarGz decodes (handlers_fs.go:491-514). Success is the empty
// JSON object.
//
// # Why in memory
//
// The route reads the whole archive before writing anything (handlers_fs.go:103,
// "refuse the whole archive before writing"), and the SDK builds the tarball in
// memory too (write-file-archive.js). Streaming would only change where the
// buffering lives, so it stays here where a test can read it back.
func (c *Client) WriteFiles(ctx context.Context, sessionID, cwd string, files []File) error {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		hdr := &tar.Header{
			Name:     f.Name,
			Mode:     f.Mode,
			Size:     int64(len(f.Content)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return fmt.Errorf("encode %q: %w", f.Name, err)
		}
		if _, err := tw.Write(f.Content); err != nil {
			return fmt.Errorf("encode %q: %w", f.Name, err)
		}
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("close the tar: %w", err)
	}
	if err := gz.Close(); err != nil {
		return fmt.Errorf("close the gzip: %w", err)
	}

	path := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/fs/write"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, &buf)
	if err != nil {
		return fmt.Errorf("build the POST request: %w", err)
	}
	req.Header.Set("Content-Type", "application/gzip")
	req.Header.Set("x-cwd", cwd)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)

	httpc := *c.http
	if httpc.Timeout == 0 {
		httpc.Timeout = c.timeout
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return readAPIError(resp)
	}
	return nil
}

// ReadFile reads path in the session and returns its bytes for the caller to
// copy and close.
//
// The request is `{path, cwd}` JSON with Accept application/octet-stream; a
// success is the RAW file bytes — not JSON — so the body is handed back
// unread, and a missing file is a *Error with file_not_found. A cwd is needed
// only for a relative path (handlers_fs_read_mkdir.go:285-291), which is why it
// is omitempty on the request.
func (c *Client) ReadFile(ctx context.Context, sessionID, path, cwd string) (io.ReadCloser, error) {
	body, err := json.Marshal(fsPathRequest{Path: path, Cwd: cwd})
	if err != nil {
		return nil, fmt.Errorf("encode the read request: %w", err)
	}
	url := "/v2/sandboxes/sessions/" + url.PathEscape(sessionID) + "/fs/read"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("build the POST request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("Authorization", "Bearer "+c.token)

	httpc := *c.http
	if httpc.Timeout == 0 {
		httpc.Timeout = c.timeout
	}
	resp, err := httpc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("POST %s: %w", url, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		// readAPIError reads the body it is given; close it here because the
		// caller is not handed a reader to close on this path.
		err := readAPIError(resp)
		resp.Body.Close()
		return nil, err
	}
	return resp.Body, nil
}

// Mkdir creates path (and missing parents) in the session.
//
// The request is the same `{path, cwd}` body as ReadFile and the answer is the
// empty JSON object; the route's `mkdir -p` makes a second call on an existing
// directory a success rather than an EEXIST (handlers_fs_read_mkdir.go:62-96).
func (c *Client) Mkdir(ctx context.Context, sessionID, path, cwd string) error {
	return c.do(ctx, http.MethodPost,
		"/v2/sandboxes/sessions/"+url.PathEscape(sessionID)+"/fs/mkdir",
		nil, fsPathRequest{Path: path, Cwd: cwd}, nil)
}

// send performs a request with a JSON body and the caller's Accept, returning the
// response for the caller to read. A nil body sends no body and no Content-Type.
//
// # The timeout it inherits
//
// It is bounded the way do is: a Timeout the caller put on the http.Client wins,
// and otherwise the client's own DEFAULT applies. That is deliberate, because both
// of its callers — StartDetached and postStdin — read one small JSON answer, and a
// daemon that accepted the connection and then stalled must fail the call rather
// than hang the CLI: neither passes a deadline (context.Background()), so the
// client timeout is the only bound there is.
//
// THE STREAMING PATHS DO NOT USE THIS. Exec's NDJSON wait stream and readLogs
// clear the timeout themselves, because there the body arrives over time and a
// fixed cap would truncate a long command or a large replay.
func (c *Client) send(ctx context.Context, method, path string, body []byte, accept string) (*http.Response, error) {
	if c.base == "" {
		return nil, errors.New("no daemon address")
	}
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rdr)
	if err != nil {
		return nil, fmt.Errorf("build the %s request: %w", method, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Authorization", "Bearer "+c.token)

	httpc := *c.http
	if httpc.Timeout == 0 {
		httpc.Timeout = c.timeout
	}
	return httpc.Do(req)
}
