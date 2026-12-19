package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"aiboxd/internal/app"
	"aiboxd/internal/ports"
)

// HandlerFunc is what every route in the table is served by. S1/S2 register
// unimplemented routes only; S3 supplies the real handlers with this
// signature, so the dispatcher never needs to change.
//
// A handler returns an error and the dispatcher renders it through writeError.
// Handlers do not touch the response writer's error path themselves, which is
// what makes "one envelope" enforceable rather than a convention.
type HandlerFunc func(w http.ResponseWriter, r *http.Request, p Params) error

// Params carries the matched path parameters. A name absent from the pattern
// is absent from the map, so a handler that needs {name} can tell the
// difference between "" and not-this-route.
type Params map[string]string

// route is one entry in the table: the exact method and path pattern, with
// {param} segments, plus the handler that answers it.
type route struct {
	method  string
	pattern string
	// handler is nil when the route is registered but deliberately not served.
	// That is the ONLY thing that makes a route 501, so "known but refused" is
	// represented structurally rather than by a string compare.
	handler HandlerFunc
	// bind builds this route's handler from the server's dependencies. It is
	// nil only when handler is nil: a route is either bound to a real handler
	// or has none, and having two ways to express "served" would let a route
	// drift between them.
	bind func(*Server) HandlerFunc
}

// status is what a request to this route answers when no handler is attached.
func (rt route) status() int {
	if rt.handler == nil {
		return http.StatusNotImplemented
	}
	return http.StatusOK
}

// isFsRoute reports whether this route's body is a guest file-system payload
// rather than a JSON request.
//
// The fs routes are the only ones whose body is not a small JSON object: fs/write
// carries a tar.gz and read/mkdir carry {path, cwd}. They own their size bounds
// in the handler (fsWriteMaxBody, fsRequestMaxBytes), so the router must not
// impose the JSON requestBodyMaxBytes on them. They are recognised by the /fs/
// path segment they all share; the two command routes (/logs, /finish) are JSON
// or empty and stay under the JSON cap.
func (rt route) isFsRoute() bool {
	return strings.Contains(rt.pattern, "/fs/")
}

// segments splits a pattern into its literal and parameter parts.
func (rt route) segments() []string { return strings.Split(strings.Trim(rt.pattern, "/"), "/") }

// routes is the full table. The paths are the ones the pinned SDK actually
// requests, taken from conformance/capture.jsonl, including the real API's
// inconsistencies, which are reproduced rather than tidied:
//
//   - POST /v3/sandboxes is the only v3 route; everything else is v2
//     (capture.jsonl:1 is the only /v3 request).
//   - GET /v2/sandboxes takes the `project` query key while
//     GET /v2/sandboxes/{name} takes `projectId` (capture.jsonl:25 vs :23).
//   - Query keys are NOT registered here: the SDK appends teamId to every
//     request and projectId/project to the two list/get ones, so rejecting
//     unknown query keys would reject the real client. They are validated per
//     handler in S3.
//
// Two routes are GET-reachable in the SDK beyond the captured ten: the command
// log/finish endpoints the SDK falls back to when a stream is truncated
// (api-client.js:278-290). They are registered because the SDK requests them,
// and marked unsupported because S3 owns streaming.
func routes() []route {
	return []route{
		// POST /v3/sandboxes — create (capture.jsonl:1).
		{method: http.MethodPost, pattern: "/v3/sandboxes", bind: (*Server).bindCreate},

		// GET /v2/sandboxes — list (capture.jsonl:25, query key `project`).
		{method: http.MethodGet, pattern: "/v2/sandboxes", bind: (*Server).bindList},

		// THE SNAPSHOT ROUTES COME BEFORE {name} AND MUST STAY THERE.
		//
		// lookup walks this table in order and takes the FIRST match, and both
		// GET /v2/sandboxes/snapshots and GET /v2/sandboxes/{name} are three
		// segments: registered below the name route, the listing would be
		// answered by it with 404 sandbox_not_found. Only table ORDER separates
		// a literal from a {param}, so TestSnapshotRoutesNotShadowedByNameRoute
		// walks the dispatcher and fails if any of these resolves elsewhere.
		//
		// The cost, recorded rather than hidden: a sandbox NAMED "snapshots" is
		// unreachable by GET, because the literal wins. Names are chosen by the
		// client, and a client that picks one this API reserves has collided
		// with a route — the same trade the real API makes.

		// POST .../sessions/{sessionID}/snapshot — capture and stop
		// (api-client.js:586-594). Body {expiration?} or none.
		{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/snapshot", bind: (*Server).bindSnapshotSession},

		// GET /v2/sandboxes/snapshots — list (api-client.js:602-605).
		{method: http.MethodGet, pattern: "/v2/sandboxes/snapshots", bind: (*Server).bindSnapshotList},

		// GET and DELETE /v2/sandboxes/snapshots/{snapshotID}
		// (api-client.js:595-605). Neither is wrapped by withResume, so their
		// 410 is snapshot_not_found and nothing retries it.
		{method: http.MethodGet, pattern: "/v2/sandboxes/snapshots/{snapshotID}", bind: (*Server).bindSnapshotGet},
		{method: http.MethodDelete, pattern: "/v2/sandboxes/snapshots/{snapshotID}", bind: (*Server).bindSnapshotDelete},

		// GET /v2/sandboxes/{name} — get (capture.jsonl:23, query `projectId`).
		{method: http.MethodGet, pattern: "/v2/sandboxes/{name}", bind: (*Server).bindGet},

		// POST /v2/sandboxes/sessions/{sessionID}/cmd — run command, waiting
		// (NDJSON) or detached (JSON) form (capture.jsonl:3,5,13).
		{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/cmd", bind: (*Server).bindCommand},

		// POST .../cmd/{cmdID}/stdin — offset probe, data write, close
		// (capture.jsonl:15,17,19).
		{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}/stdin", bind: (*Server).bindCommandStdin},

		// GET .../cmd/{cmdID}?wait=true — finish marker. The SDK requests this
		// when a POST stream ended before its final line (api-client.js:278-290),
		// so the path is part of the contract even though the 13 captured
		// requests did not reach it.
		{method: http.MethodGet, pattern: "/v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}", bind: (*Server).bindCommandGet},

		// GET .../cmd/{cmdID}/logs — NDJSON replay of {stream,data} lines, the
		// other half of the same recovery path (api-client.js:540-555).
		{method: http.MethodGet, pattern: "/v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}/logs", bind: (*Server).bindCommandLogs},

		// POST .../fs/write — tar.gz body, x-cwd header, "{}" response
		// (capture.jsonl:7-8).
		{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/fs/write", bind: (*Server).bindFsWrite},

		// POST .../fs/read — body {path, cwd}, response application/octet-stream
		// with the raw bytes, 404 for a missing file (capture.jsonl:9-10,
		// api-client.js:410-437).
		{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/fs/read", bind: (*Server).bindFsRead},

		// POST .../fs/mkdir — body {path, cwd}, "{}" response
		// (capture.jsonl:11-12, api-client.js:338-347).
		{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/fs/mkdir", bind: (*Server).bindFsMkdir},

		// POST .../stop — bodyless, content-length 0 (capture.jsonl:21). The
		// response carries ONLY {"session": {...}} (capture.jsonl:22): no
		// sandbox and no routes, unlike the create/get body.
		{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/stop", bind: (*Server).bindStop},
	}
}

// Server dispatches to the route table. It implements http.Handler so it can be
// mounted by the binary without a second entry point.
type Server struct {
	table  []route
	create *app.CreateSandbox
	repo   *app.Repo
	images imageMap
	views  *viewStore
	// run starts a command whose output arrives incrementally, and commands
	// retains what it produced for the two recovery endpoints. Both are set by
	// the composition root; run is nil until then, unlike the fields above,
	// because a server that cannot run a command is a working server for every
	// other route.
	run      *app.RunCommand
	commands *commandRegistry
	// commandIDs mints command ids for this server. The registry is keyed by
	// (sandbox id, command id), so a counter is enough and a reader can follow
	// one command through a log.
	commandIDs *commandIDs
	// stop is the teardown use case. Like run it is set by the composition root
	// after construction, because it needs the same Deps the create use case was
	// built from; until then the stop route answers 501.
	stop *app.StopSandbox
	// resume is the use case behind GET ?resume=true. It is set after
	// construction for the same reason as stop, and a plain GET (no resume=true)
	// does not need it: the read route serves every state without it.
	resume *app.ResumeSandbox
	// snapshots is the explicit-snapshot service behind the four snapshot
	// routes. Like stop and resume it is installed after construction by the
	// composition root, because it needs the same Deps those use cases were
	// built from; until then every snapshot route answers a typed 501.
	snapshots *app.SnapshotService
	// fs is the guest control channel the fs/write, fs/read and fs/mkdir
	// routes issue their commands on, and machines resolves a ref to the
	// runtime handle that owns it. Both are set after construction for the same
	// reason as run and stop; until then every fs route answers 501.
	//
	// fs/write is here — not on a port of its own — because a file write is one
	// exec inside the CONTAINER, the same mechanism the other two use. It was
	// originally routed through a separate ports.FileWriter that copied into the
	// guest's shared directory, which no container can see: the write succeeded
	// and the file was invisible at the requested path.
	//
	// machines is held directly rather than reached through a use case: an fs
	// route addresses a machine, it does not run a use case with a
	// sandbox-state transition, so there is nothing for one to add except a
	// second place for the traversal and state rules to live.
	machines *app.Machines
	// fs is the guest control channel the fs/read and fs/mkdir routes issue
	// their commands on. It is the SAME ports.Agent the command route reaches
	// through app.RunCommand, held directly for the same reason machines is: a
	// read is one exec, not a use case with a sandbox-state transition, and this
	// package must not acquire a second opinion about readiness.
	//
	// It is nil until SetFileSystem is called, and the composition root leaves
	// that unwired for the fake backend, so both routes answer a typed 501 there
	// (the fs/write rule, handlers_fs.go:85-87).
	fs ports.Agent
	// stdin is the guest channel the stdin route writes through, set by
	// SetStdinWriter. It is nil until then, and the composition root leaves it
	// unwired for the fake backend — the placeholder guest behind the fake would
	// otherwise answer a write that never happened. The handler's unset branch
	// answers a typed 501 (handlers_stdin.go:40-43), never a panic and never a
	// 500.
	stdin ports.StdinWriter
	// gidPolicy is the operator's -gid-policy, installed once by the composition
	// root and read by every create.
	//
	// It lives on the server because a HandlerFunc has no per-request channel
	// for configuration (func(*Server, ResponseWriter, *Request)), and it must
	// reach app.CreateCommand or the setting is inert for every sandbox a
	// client creates — which is every sandbox in practice, since run()'s demo is
	// not what an SDK talks to.
	//
	// The type is app's: this package already imports app for the use cases, and
	// UserGroupPolicy is a plain domain value that app carries on
	// CreateCommand.GIDPolicy. Taking it from app keeps this package's
	// dependency set unchanged.
	gidPolicy app.UserGroupPolicy
	// dns is the guest resolver list, installed once by the composition root
	// through Server.SetDNS and read by every create, for the same reasons as
	// gidPolicy: a HandlerFunc has no per-request channel for configuration, and
	// the resolvers are a startup decision, so re-deriving them per request
	// would make a sandbox's resolver depend on when it was created.
	//
	// It is NOT defaulted here. An empty list reaches app.CreateCommand.DNS as
	// empty and the use case refuses it before anything boots, which is the
	// behaviour a missing -dns must have on this path too.
	dns []string
	// token is the shared bearer token every request must present, installed
	// once by the composition root through ServerOptions. It is compared in
	// constant time (auth.go) and never logged or echoed.
	//
	// It is a CONSTRUCTOR argument rather than a Set... method because a server
	// built without it refuses every request: making it optional would create a
	// window in which a caller had a Server it could serve. The empty value is
	// still handled — authorize refuses everything — so the failure mode of a
	// zero Server is "closed", never "open".
	token string
}

// ServerOptions carries what the composition root installs on a Server at
// construction time.
//
// It is a struct with one field today. That is deliberate: the alternative is a
// third and fourth positional parameter on a constructor four call sites
// already depend on, and the next option would be a fifth.
type ServerOptions struct {
	// AuthToken is the shared bearer token every request must present. Empty
	// means the server refuses every request (fail closed), NOT that auth is
	// disabled: there is no way to build an unauthenticated Server.
	AuthToken string
}

// NewSandboxServer builds the server over the route table with the use cases it
// needs: the create use case, the catalogue it writes into, the image map, and
// the options the composition root supplies.
//
// A nil use case is a programming error at wiring time, so it panics rather
// than accepting every request and answering 500 — the same reasoning as
// app.NewCreateSandbox's panicking constructor.
//
// ServerOptions is a struct rather than a growing argument list because every
// field on it is OPTIONAL at this layer except the token, and the token's
// absence is a refusal rather than a panic: a caller that built a Server some
// other way than the binary does gets a server that answers 401 to everything,
// which is the safe direction for a root-owned control plane.
func NewSandboxServer(create *app.CreateSandbox, repo *app.Repo, images imageMap, opts ServerOptions) *Server {
	if create == nil || repo == nil {
		panic("httpapi: NewSandboxServer needs a create use case and a repo")
	}
	if len(images.Images) == 0 {
		panic("httpapi: NewSandboxServer needs a non-empty image map")
	}
	s := &Server{
		table:      routes(),
		create:     create,
		repo:       repo,
		images:     images,
		views:      newViewStore(),
		run:        nil, // set by SetCommandRunner; the command routes refuse until then
		commands:   newCommandRegistry(),
		commandIDs: &commandIDs{},
		// An empty token is carried as the empty string, not rejected here:
		// authorize refuses every request when it is empty, which fails CLOSED.
		// Rejecting it at construction would only move the failure earlier
		// without closing anything.
		token: opts.AuthToken,
	}
	// The three command rows bind unconditionally; the handlers themselves
	// refuse with 501 while run is nil, which keeps "not wired" and "not served"
	// distinguishable in the table.
	for i := range s.table {
		if s.table[i].bind != nil {
			s.table[i].handler = s.table[i].bind(s)
		}
	}
	return s
}

// SetCommandRunner wires the command use case into a built server.
//
// It is separate from NewSandboxServer because the command use case needs the
// same Deps the create use case was built from, and the router already has a
// signature callers depend on. Before it is called the three command handlers
// answer 501, which is the same answer the route table gives an unserved route:
// the listener starts, every other route works, and the one that cannot work
// says so instead of failing an obscure way.
//
// A nil runner is refused: "no command runner" is a wiring bug that must fail at
// the call that expresses it.
func (s *Server) SetCommandRunner(run *app.RunCommand) {
	if run == nil {
		panic("httpapi: SetCommandRunner needs a run command use case")
	}
	s.run = run
}

// SetStopRunner wires the stop use case into a built server, for the same reason
// SetCommandRunner exists: the use case needs the Deps the create use case was
// built from, and the constructor signature is already depended on. Before it is
// called the stop route answers 501, not a 500.
func (s *Server) SetStopRunner(stop *app.StopSandbox) {
	if stop == nil {
		panic("httpapi: SetStopRunner needs a stop use case")
	}
	s.stop = stop
}

// SetResumeRunner wires the resume use case into a built server, for the same
// reason SetStopRunner exists. Before it is called GET ?resume=true answers 501
// and a plain GET is unaffected — only the resume path needs the use case.
func (s *Server) SetResumeRunner(resume *app.ResumeSandbox) {
	if resume == nil {
		panic("httpapi: SetResumeRunner needs a resume use case")
	}
	s.resume = resume
}

// SetSnapshots wires the explicit-snapshot service into a built server, for the
// same reason SetStopRunner exists: the service needs the Deps the create use
// case was built from, and the constructor signature is already depended on.
// Before it is called the four snapshot routes answer 501, not a 500 and not a
// panic.
func (s *Server) SetSnapshots(snapshots *app.SnapshotService) {
	if snapshots == nil {
		panic("httpapi: SetSnapshots needs a snapshot service")
	}
	s.snapshots = snapshots
}

// SetFileSystem wires the guest control channel the fs/write, fs/read and
// fs/mkdir routes run their commands on, plus the machine registry that resolves
// a sandbox's ref to it.
//
// It replaces SetFileWriter, which wired a separate ports.FileWriter that
// delivered bytes with kata CopyFile into the GUEST's shared directory. That
// directory is not in any container's mount namespace, so the copy succeeded and
// the file never appeared at the requested path. All three fs routes now go
// through the one channel that execs INSIDE the container.
//
// A nil agent is refused: the alternative is a 500 on every request, which is a
// wiring bug reported as a client error. Before this is called all three routes
// answer 501, not 500.
func (s *Server) SetFileSystem(agent ports.Agent, machines *app.Machines) {
	if agent == nil {
		panic("httpapi: SetFileSystem needs an agent")
	}
	if machines == nil {
		panic("httpapi: SetFileSystem needs the machine registry")
	}
	s.fs = agent
	s.machines = machines
}

// SetGIDPolicy installs the operator's -gid-policy for every sandbox this
// server creates.//
// Without it every create carries the zero policy (GIDRoot), so a binary started
// with -gid-policy=from-uid would still hand the guest a root-group container
// for every SDK-created sandbox, with nothing reporting the mismatch.
//
// It takes app.UserGroupPolicy rather than importing internal/domain: the value
// is carried by app.CreateCommand.GIDPolicy, this package already depends on
// app, and a new first-class dependency here is a decision this change is not
// making.
func (s *Server) SetGIDPolicy(policy app.UserGroupPolicy) { s.gidPolicy = policy }

// SetDNS installs the resolved guest resolver list for every sandbox this server
// creates.
//
// The list is resolution output (-dns, AIBOXD_DNS, or derived from the host),
// stored as a COPY: the slice outlives the call, and a caller that reused its
// buffer would otherwise change the resolver every later sandbox receives.
//
// Without this install every SDK-created sandbox would carry no resolver and the
// use case would refuse the create — loudly, which is the intended behaviour for
// a daemon that resolved none. It is never silently replaced by a default.
func (s *Server) SetDNS(servers []string) {
	if servers == nil {
		s.dns = nil
		return
	}
	s.dns = append([]string(nil), servers...)
}

// Binding functions keep the route table readable: each row names a method here
// rather than closing over a Server inside the literal.
func (s *Server) bindCreate() HandlerFunc { return s.handleCreate }
func (s *Server) bindGet() HandlerFunc    { return s.handleGet }
func (s *Server) bindList() HandlerFunc   { return s.handleList }

func (s *Server) bindCommand() HandlerFunc     { return s.handleCommand }
func (s *Server) bindCommandGet() HandlerFunc  { return s.handleCommandGet }
func (s *Server) bindCommandLogs() HandlerFunc { return s.handleCommandLogs }
func (s *Server) bindCommandStdin() HandlerFunc {
	return s.handleCommandStdin
}
func (s *Server) bindStop() HandlerFunc { return s.handleStop }
func (s *Server) bindSnapshotSession() HandlerFunc {
	return s.handleSnapshotSession
}
func (s *Server) bindSnapshotList() HandlerFunc   { return s.handleSnapshotList }
func (s *Server) bindSnapshotGet() HandlerFunc    { return s.handleSnapshotGet }
func (s *Server) bindSnapshotDelete() HandlerFunc { return s.handleSnapshotDelete }
func (s *Server) bindFsWrite() HandlerFunc        { return s.handleFsWrite }
func (s *Server) bindFsRead() HandlerFunc         { return s.handleFsRead }
func (s *Server) bindFsMkdir() HandlerFunc        { return s.handleFsMkdir }
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// AUTH FIRST, before the path is looked at, before the route table is
	// walked and before any handler can decode a body or reach a use case.
	//
	// The ordering is the requirement, not a convenience: an unauthenticated
	// POST /v3/sandboxes must leave no sandbox, no artifact and no jail, and the
	// only way to guarantee that for every present and future route is to
	// refuse before the dispatcher decides which route it even is. It also
	// means an unknown path and a method mismatch are 401 rather than 404/405
	// to an unauthenticated caller — this API does not enumerate its surface to
	// callers who have no credential (TestEveryRouteRejectsAMissingToken).
	//
	// An empty configured token makes every request fail here (authorize), so a
	// Server that was never given one is closed rather than open.
	if err := s.authorize(r); err != nil {
		writeError(w, err)
		return
	}

	p, rt, err := s.lookup(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if rt.handler == nil {
		// Registered and deliberately not served. 501, never the generic 404:
		// "we know this route and refuse it" must never look like "this URL is
		// wrong", because those are different client bugs with different fixes.
		writeError(w, errorf(CodeNotImplemented, "%s %s is registered but not served yet", r.Method, rt.pattern))
		return
	}
	// The JSON API's bodies are small; requestBodyMaxBytes bounds them, so a
	// route added later cannot inherit decodeJSON's unbounded read. It is
	// applied AFTER authorization and route resolution so an unauthenticated or
	// unroutable request keeps its 401/404 answer regardless of body size, and it
	// is a hard transport bound (http.MaxBytesReader): the body is refused as it
	// is read rather than buffered and then rejected, which is what makes the
	// bound also a memory bound.
	//
	// The fs routes are NOT JSON and carry their own, much larger bounds: a
	// tar.gz upload serves fsWriteMaxBody (handlers_fs.go:54, a 256 MiB ceiling)
	// and read/mkdir serve fsRequestMaxBytes (handlers_fs_read_mkdir.go:59). This
	// cap would truncate a valid archive far below what the handler accepts, so it
	// is the handler, not the router, that must own the fs bound.
	if r.Body != nil && !rt.isFsRoute() {
		r.Body = http.MaxBytesReader(w, r.Body, requestBodyMaxBytes)
	}
	if err := rt.handler(w, r, p); err != nil {
		writeError(w, err)
	}
}

// lookup resolves a request to a route and its params, or returns the error the
// client should receive.
func (s *Server) lookup(r *http.Request) (Params, route, error) {
	pathOnly := r.URL.Path

	var methodMismatch bool
	for _, rt := range s.table {
		p, ok := matchPath(rt.segments(), pathOnly)
		if !ok {
			continue
		}
		if rt.method != r.Method {
			methodMismatch = true
			continue
		}
		return p, rt, nil
	}
	if methodMismatch {
		// The URL exists; this method does not. 405 rather than 404 says
		// which of the two problems it is; it is still a 4xx, so it is not
		// retried (with-retry.js:34-51 retries 429 and 5xx only).
		return nil, route{}, errorf(CodeMethodNotAllowed, "%s is not allowed on %s", r.Method, pathOnly)
	}
	return nil, route{}, errorf(CodeNotFound, "no route for %s %s", r.Method, pathOnly)
}

// matchPath reports whether a pattern matches a request path, and captures
// {param} segments. A trailing slash is significant: the SDK never sends one.
func matchPath(pattern []string, path string) (Params, bool) {
	got := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(got) != len(pattern) {
		return nil, false
	}
	var p Params
	for i, want := range pattern {
		switch {
		case strings.HasPrefix(want, "{") && strings.HasSuffix(want, "}"):
			name := want[1 : len(want)-1]
			if got[i] == "" {
				// An empty segment is not a value: /v2/sandboxes//cmd must not
				// match {sessionID} with "".
				return nil, false
			}
			if p == nil {
				p = Params{}
			}
			p[name] = got[i]
		case want != got[i]:
			return nil, false
		}
	}
	return p, true
}

// requestBodyMaxBytes bounds every request body this API decodes. 1 MiB fits the
// largest real body (an exec with argv, env and stdin framing) with room to
// spare, while a body past it is not a request any route serves. See ServeHTTP
// for where it is applied and why it is a transport bound.
const requestBodyMaxBytes = 1 << 20

// decodeJSON reads a request body into v, rejecting unknown fields.
//
// This is STRICTER than the real API and deliberately so. The real API ignores
// what it does not understand; here a field we do not implement would otherwise
// be silently dropped and the client would learn about it much later, when the
// sandbox behaves differently from what it asked for. The SDK only sends the
// fields it means (capture.jsonl:1,3,5,9,11,13), so a rejection is a signal
// that we are missing a parameter rather than that the client is wrong.
//
// An empty body is valid: POST .../stop sends content-length 0
// (capture.jsonl:21), which is not "no JSON" and must not be a 400.
//
// A body refused by ServeHTTP's requestBodyMaxBytes surfaces here as
// *http.MaxBytesError and is reported as the same bad_request a malformed body
// gets, so a caller sees one envelope for "the body was the problem".
func decodeJSON(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if errors.Is(err, io.EOF) {
		return nil
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		// A refused body is the caller's error, and this is the same envelope a
		// malformed one gets. The limit is quoted so the caller knows the bound.
		return errorf(CodeBadRequest, "request body exceeds %d bytes", tooBig.Limit)
	}
	if err != nil {
		return errorf(CodeBadRequest, "invalid request body: %v", err)
	}
	// A second JSON value in the body means the caller sent something we would
	// silently ignore.
	if dec.More() {
		return errorf(CodeBadRequest, "request body has trailing data after the JSON object")
	}
	return nil
}
