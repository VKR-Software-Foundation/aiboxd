package client

import (
	"context"
	"net/http"
	"net/url"
)

// The sandbox and session verbs: what a client does to a sandbox that exists or
// is being created.

// Sandbox is one sandbox as the wire describes it (the daemon's SandboxDTO).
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
	// wire field of the sandbox: the daemon answers a sandbox read as
	// SandboxAndSessionResponse — `{"sandbox": {...}, "session": {...},
	// "routes": []}` — with the session a SIBLING, so the client fills this from
	// that sibling after decoding (attachSession) and Get, Create and Resume each
	// call it. The tag is "-" on purpose: a decode into this field would read a
	// key the daemon never sends, and the body a fixture invented would look
	// right while the real `get` printed nothing.
	//
	// List does not attach one, because its DTO carries no session; there the
	// zero value is the honest answer. The zero value also means "the daemon
	// reported none" for a running session, whose body omits the fields.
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

// Session is one session as the wire describes it (the daemon's SessionDTO).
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

// CreateRequest is the POST /v3/sandboxes body. Its field names are the
// server's createRequest, whose decoder REJECTS unknown fields: an extra key
// here would turn every create into a 400.
//
// ProjectID is required by the route but means nothing to this backend, so the
// CLI supplies the same placeholder default it sends for every sandbox and the
// field stays settable for a caller that has a real one.
//
// Image and Source are ALTERNATIVE sources and the route refuses both together.
// Both are omitempty because an image create must not send an empty `source:{}`
// and a snapshot create must not send an empty `image` — the route's "image is
// required" check is on the string, not on the key, but the pair check is on
// presence, so an empty object would be read as a second source.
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
// both answer: the sandbox under "sandbox" and the current session under
// "session", as SIBLINGS. A missing unwrap is the bug this type exists to make
// impossible — a flat decode yields an EMPTY name rather than a compile error —
// and the sibling is why Get, Create and Resume call attachSession: Session is
// not reachable through the sandbox value.
type sandboxResponse struct {
	Sandbox Sandbox `json:"sandbox"`
	Session Session `json:"session"`
}

// sandboxListResponse is GET /v2/sandboxes.
type sandboxListResponse struct {
	Sandboxes []Sandbox `json:"sandboxes"`
}

// sessionResponse is POST .../stop and .../snapshot.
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

// resumeResponse is GET ?resume=true. Resumed is a POINTER because the daemon
// OMITS the key on a plain GET: present-and-false is "asked, nothing booted",
// absent is "never asked", and this call only ever asks.
type resumeResponse struct {
	Sandbox Sandbox `json:"sandbox"`
	Session Session `json:"session"`
	Resumed *bool   `json:"resumed"`
}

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
// It takes a SESSION id, because the route does. Callers holding a name read the
// current session from Get first.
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
