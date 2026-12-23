// Package dto holds the wire shapes this adapter emits: the response bodies,
// the command-log records and the request bodies the fs and snapshot routes
// decode. They are the SHAPE the pinned SDK parses, separated from the handlers
// that render them so a body's contract can be read — and golden-tested — on its
// own.
//
// Nothing here reaches a use case: a DTO is built from a rendered value and
// marshalled. The one function that translates an aggregate's lifecycle into the
// wire status string lives here too (wire_status.go), because both DTO families
// it feeds are declared here.
package dto

// Wire DTOs. Every field and its required-ness comes from the pinned SDK's zod
// validators, not from the observed bytes: conformance/node_modules/@vercel/
// sandbox/dist/api-client/validators.js. FINDINGS.md §3 records the same
// requirements as the errors zod produced when a field was absent.
//
// Field ORDER here is the declaration order, and encoding/json emits it, so the
// golden fixtures in testdata/ are stable. Optional fields the SDK declares with
// .optional() are omitted where we have no value for them; a required field is
// never omitted, and a nullable one is always emitted (see CursorPagination.Next).

// CreateSandboxResponse answers POST /v3/sandboxes, GET /v2/sandboxes/{name}
// and the resume path. All three fields are required
// (validators.js:254-259, SandboxAndSessionResponse):
//
//	path=[sandbox] Invalid input: expected object, received undefined
//	path=[session] ...
//	path=[routes] Invalid input: expected array, expected undefined
//
// routes is a required array, so [] is sent rather than omitted (capture.jsonl:2).
type CreateSandboxResponse struct {
	Sandbox SandboxDTO `json:"sandbox"`
	Session SessionDTO `json:"session"`
	Routes  []RouteDTO `json:"routes"`
}

// SandboxAndSessionResponse is the GET /v2/sandboxes/{name} body. It is the
// same shape as the create response (sandbox.js:477-479 reads the same three
// keys), kept as a distinct type so a future divergence is a compile error
// rather than a silent one.
//
// Resumed is emitted ONLY when the request carried ?resume=true. A plain GET is
// not wrapped in withResume (sandbox.js:490-518), so a client that never asked
// for a resume must not receive a field telling it one happened — and an
// omitempty pointer keeps a plain GET's body byte-identical to the pre-resume
// contract.
type SandboxAndSessionResponse struct {
	Sandbox SandboxDTO `json:"sandbox"`
	Session SessionDTO `json:"session"`
	Routes  []RouteDTO `json:"routes"`
	Resumed *bool      `json:"resumed,omitempty"`
}

// UpdateSandboxResponse answers DELETE /v2/sandboxes/{name}. The pinned SDK
// validates this shape even though delete() discards the parsed body
// (validators.js: UpdateSandboxResponse = z.object({sandbox: Sandbox, routes:
// z.array(SandboxRoute).optional()})), so a 204 or an empty body throws in the
// client. The sandbox is the deleted sandbox with every required field; routes
// is optional and omitted.
type UpdateSandboxResponse struct {
	Sandbox SandboxDTO `json:"sandbox"`
	// Routes is a pointer so update can answer an empty routes array for an
	// explicit clear while delete still omits the optional key.
	Routes *[]RouteDTO `json:"routes,omitempty"`
}

// SandboxDTO is the wire sandbox (validators.js:199-248). Required:
// name, persistent, createdAt, updatedAt, currentSessionId, status. Everything
// else there is .optional() and is not emitted: this backend has no region,
// failover or mount concept to report, and inventing one would be a claim it
// cannot back.
//
// status is Session.shape.status — the SAME seven-value enum as the session,
// not a sandbox-only one (validators.js:220).
type SandboxDTO struct {
	Name             string `json:"name"`
	Persistent       bool   `json:"persistent"`
	CreatedAt        int64  `json:"createdAt"`
	UpdatedAt        int64  `json:"updatedAt"`
	CurrentSessionID string `json:"currentSessionId"`
	Status           string `json:"status"`
	// CurrentSnapshotID is the explicit snapshot this sandbox's writable came
	// from, or "" (validators.js:219 `.optional()`). It is omitted while unset,
	// which is what keeps every pre-snapshot body — and the golden fixtures —
	// byte-identical. After a snapshot session it names the capture the stopped
	// sandbox can be resumed from.
	CurrentSnapshotID string `json:"currentSnapshotId,omitempty"`
}

// SessionDTO is the wire session (validators.js:78-112). The ten required
// fields are listed by TestSessionCarriesEveryZodField against the validator's
// line range.
//
// The four optional fields below are emitted ONLY when they have a value, so a
// plain running session still renders exactly the ten required keys. Each is a
// fact the SDK's own Session type carries (validators.js:94-101) and that a
// snapshot session has and a plain one does not:
//
//	stopReason        why the session ended ("snapshot" for a capture)
//	stoppedAt         when it ended
//	sourceSnapshotId  the snapshot a create-from-snapshot booted from
//	snapshottedAt     when the current snapshot was captured
//
// They are POINTERS where a zero is a real value (milliseconds since the
// epoch): omitempty cannot express "absent" for a plain int64 would emit 0,
// which the SDK reads as "1 January 1970".
type SessionDTO struct {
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

	StoppedAt        *int64 `json:"stoppedAt,omitempty"`
	StopReason       string `json:"stopReason,omitempty"`
	SourceSnapshotID string `json:"sourceSnapshotId,omitempty"`
	SnapshottedAt    *int64 `json:"snapshottedAt,omitempty"`
}

// SnapshotDTO is the wire snapshot (validators.js:118-135). The seven required
// fields come first, in declaration order: id, sourceSessionId, region, status,
// sizeBytes, createdAt, updatedAt. The optional five follow, omitted while
// unset, so a snapshot taken without an expiration or a parent does not emit a
// key the SDK would read as a value.
//
// Times are UnixMilli, not time.Time: the validator is z.number(), and a
// time.Time marshals as an RFC3339 string the SDK would reject.
type SnapshotDTO struct {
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

// CreateSnapshotResponse answers POST .../sessions/{sessionID}/snapshot
// (validators.js:194-197): both keys are required. The SDK's session.snapshot
// replaces the caller's session object with `session` (session.js:569-582), so
// that half must describe the session the capture ended.
type CreateSnapshotResponse struct {
	Snapshot SnapshotDTO `json:"snapshot"`
	Session  SessionDTO  `json:"session"`
}

// SnapshotResponse answers GET and DELETE /v2/sandboxes/snapshots/{snapshotID}
// (validators.js:198): snapshot is required, and DELETE renders it with
// status "deleted".
type SnapshotResponse struct {
	Snapshot SnapshotDTO `json:"snapshot"`
}

// SnapshotsResponse answers GET /v2/sandboxes/snapshots (validators.js:180-183).
// Snapshots is []SnapshotDTO, and handlers always pass a non-nil slice: a null
// here fails the validator, and the SDK does not retry it.
type SnapshotsResponse struct {
	Snapshots  []SnapshotDTO    `json:"snapshots"`
	Pagination CursorPagination `json:"pagination"`
}

// RouteDTO is one exposed port (validators.js:113-117): url, subdomain, port
// are all required.
type RouteDTO struct {
	URL       string `json:"url"`
	Subdomain string `json:"subdomain"`
	DHCPort   int    `json:"port"`
}

// CommandDTO is the wire command (validators.js:140-149). Required:
// id, name, args, cwd, sessionId, exitCode, startedAt. The command name is
// "name", NOT "command": emitting "command" yields
// path=[command,name] expected string and the SDK refuses the stream
// (FINDINGS.md §4).
//
// ExitCode is *int, not int: a running command has no exit code and the
// metadata line must say exitCode:null (validators.js:146
// `exitCode: z.number().nullable()`), while the finished line must carry a
// number (CommandFinished extends it with `exitCode: z.number()`, :150).
type CommandDTO struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Args      []string `json:"args"`
	Cwd       string   `json:"cwd"`
	SessionID string   `json:"sessionId"`
	ExitCode  *int     `json:"exitCode"`
	StartedAt int64    `json:"startedAt"`
}

// CommandResponse wraps a command in plain JSON: the detached form
// (capture.jsonl:6) and the finish-marker body (validators.js:163).
type CommandResponse struct {
	Command CommandDTO `json:"command"`
}

// CommandStdinResponse answers POST .../cmd/{id}/stdin (validators.js:162). The
// command object is required —
// "path [command] expected object, received undefined" — and bytesWritten is
// what the SDK reads to track the stdin offset. It is declared .optional() in
// the validator but command.js throws "The API did not report the bytes written
// to stdin." without it, so it is always sent.
type CommandStdinResponse struct {
	Command      CommandDTO `json:"command"`
	BytesWritten int        `json:"bytesWritten"`
}

// CommandKillRequest is the POST .../cmd/{id}/kill body (api-client.js:438-444,
// command.js:269-277): {"signal": <number>}.
//
// Signal is a POINTER so an omitted key is distinguishable from an explicit 0;
// both mean SIGTERM (15), which the use case applies. DecodeJSON's
// DisallowUnknownFields still rejects a typo'd key.
type CommandKillRequest struct {
	Signal *int `json:"signal"`
}

// CommandStdinRequest is the POST .../cmd/{id}/stdin body
// (api-client.js:458-462):
//
//	const body = {
//	  data: params.data?.length ? Buffer.from(params.data).toString("base64") : undefined,
//	  offset: params.offset,
//	  close: params.close || undefined,
//	};
//
// # Why every field is a pointer
//
// decodeJSON sets DisallowUnknownFields and treats EOF as valid, and the SDK
// sends {} as its offset probe (command.js:350-358). So the three keys must be
// MODELLED to be accepted at all — and they must be POINTERS, because "the key
// was absent" is a different request from "the key was zero":
//
//   - Data absent means a probe or a close, which must NOT dial the guest: an
//     empty WriteStreamRequest CLOSES stdin at the guest (rpc.rs:739-761). A
//     plain []byte would decode {} and a literal "" identically.
//   - Offset absent means "no position yet" (the first write, and the probe);
//     offset 0 means "you have none of my bytes". They coincide only at the
//     start, and the ledger is written to survive them diverging.
//   - Close absent means "do not close", and close:false is the same request —
//     the SDK sends close only when true (params.close || undefined), so the
//     distinction is free, but a *bool keeps "was it sent" observable.
//
// Data []byte decodes base64 for free: encoding/json decodes a JSON string into
// []byte as standard base64, which is exactly what Buffer.toString("base64")
// produces.
type CommandStdinRequest struct {
	Data   *[]byte `json:"data"`
	Offset *int    `json:"offset"`
	Close  *bool   `json:"close"`
}

// SessionResponse answers POST .../stop (validators.js:249-253): only session
// is required; sandbox and snapshot are optional and are not sent.
type SessionResponse struct {
	Session SessionDTO `json:"session"`
}

// InteractiveSessionResponse answers POST .../sessions/{sessionID}/interactive
// (validators.js:153-156): both keys are required and both are strings.
type InteractiveSessionResponse struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

// SandboxListResponse answers GET /v2/sandboxes (validators.js:260-263).
type SandboxListResponse struct {
	Sandboxes  []SandboxDTO     `json:"sandboxes"`
	Pagination CursorPagination `json:"pagination"`
}

// SessionsResponse answers GET /v2/sandboxes/sessions. Sessions is always a
// non-nil slice: a null array fails the SDK validator.
type SessionsResponse struct {
	Sessions   []SessionDTO     `json:"sessions"`
	Pagination CursorPagination `json:"pagination"`
}

// CursorPagination is validators.js:136-139: `count: z.number(), next:
// z.string().nullable()`. Both are required.
//
// Next is *string so that nil marshals as "next":null. That is not a style
// choice: a MISSING key fails the validator with "expected string", which is a
// different failure from a null, and the SDK rejects the whole response
// (FINDINGS.md §3). Never add omitempty here.
type CursorPagination struct {
	Count int     `json:"count"`
	Next  *string `json:"next"`
}
