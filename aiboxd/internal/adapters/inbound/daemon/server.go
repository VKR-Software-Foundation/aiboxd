package daemon

import (
	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/handlers"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"
)

// deps is the handler wiring the root's Server embeds. The alias keeps the
// embedded field named deps while promoting every handlers.Deps method — the
// Set* options, Drain and the Bind* route constructors — onto *Server.
type deps = handlers.Deps

// Server dispatches to the route table. It implements http.Handler so it can be
// mounted by the binary without a second entry point.
//
// It is deliberately thin: the table and the matched-route dispatcher are here
// (they are what "a route" means), and everything a route DOES, everything it
// reads, and everything it renders lives in the subpackages behind deps. Keeping
// the wiring in one struct here is what lets the handler package be tested
// without a Server and the Server be tested without a use case.
type Server struct {
	table []route
	*deps
	// token is kept beside deps rather than only inside it because the
	// DISPATCHER reads it, before any route is chosen: the gate is a property of
	// serving, not of a handler.
	//
	// It is a CONSTRUCTOR argument rather than a Set... method because a server
	// built without it refuses every request: making it optional would create a
	// window in which a caller had a Server it could serve. The empty value is
	// still handled — httpx.Authorize refuses everything — so the failure mode of
	// a zero Server is "closed", never "open".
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
// sandbox.NewCreateSandbox's panicking constructor.
//
// ServerOptions is a struct rather than a growing argument list because every
// field on it is OPTIONAL at this layer except the token, and the token's
// absence is a refusal rather than a panic: a caller that built a Server some
// other way than the binary does gets a server that answers 401 to everything,
// which is the safe direction for a root-owned control plane.
func NewSandboxServer(create *sandbox.CreateSandbox, repo *sandbox.Repo, images views.ImageMapSource, opts ServerOptions) *Server {
	if create == nil || repo == nil {
		panic("daemon: NewSandboxServer needs a create use case and a repo")
	}
	if len(images.Images) == 0 {
		panic("daemon: NewSandboxServer needs a non-empty image map")
	}
	s := &Server{
		table: routes(),
		deps: &handlers.Deps{
			Create: create,
			Repo:   repo,
			Images: images,
			Views:  views.NewStore(),
			// The command registry is minted here and lives as long as the
			// server; run is nil until SetCommandRunner, and the command routes
			// refuse until then.
			Commands:   command.NewCommandRegistry(),
			Records:    handlers.NewRecordView(),
			CommandIDs: &handlers.CommandIDs{},
			// An empty token is carried as the empty string, not rejected here:
			// httpx.Authorize refuses every request when it is empty, which fails
			// CLOSED. Rejecting it at construction would only move the failure
			// earlier without closing anything.
			Token: opts.AuthToken,
		},
		token: opts.AuthToken,
	}
	// Every route binds unconditionally; the handlers themselves refuse with 501
	// while their use case is nil, which keeps "not wired" and "not served"
	// distinguishable in the table.
	for i := range s.table {
		if s.table[i].bind != nil {
			s.table[i].handler = s.table[i].bind(s.deps)
		}
	}
	return s
}

// NewSandboxServerWithCommandRegistry builds a Server over an existing command
// registry instead of minting one inside the constructor. Callers that need a
// registry configured at construction (for example with a stdin contention
// observer) use this entry point.
func NewSandboxServerWithCommandRegistry(
	create *sandbox.CreateSandbox,
	repo *sandbox.Repo,
	images views.ImageMapSource,
	opts ServerOptions,
	commands *command.CommandRegistry,
) *Server {
	if commands == nil {
		panic("daemon: NewSandboxServerWithCommandRegistry needs a command registry")
	}
	s := NewSandboxServer(create, repo, images, opts)
	s.deps.Commands = commands
	return s
}

// Error envelope, re-exported from httpx so the wire tests can keep their
// historical spelling.
type (
	// APIError is httpx.APIError.
	APIError = httpx.APIError
	// ErrorBody is httpx.ErrorBody.
	ErrorBody = httpx.ErrorBody
	// DisagreementError is httpx.DisagreementError.
	DisagreementError = httpx.DisagreementError
)

// HandlerFunc is httpx.HandlerFunc: the signature every route is served by.
type HandlerFunc = httpx.HandlerFunc

// Params is httpx.Params: the matched path parameters.
type Params = httpx.Params

// The stable error codes, re-exported from httpx.
const (
	CodeNotFound         = httpx.CodeNotFound
	CodeNotImplemented   = httpx.CodeNotImplemented
	CodeBadRequest       = httpx.CodeBadRequest
	CodeMethodNotAllowed = httpx.CodeMethodNotAllowed
	CodeInternal         = httpx.CodeInternal

	CodeSandboxNotFound          = httpx.CodeSandboxNotFound
	CodeSandboxStopped           = httpx.CodeSandboxStopped
	CodeSandboxStopping          = httpx.CodeSandboxStopping
	CodeSandboxSnapshotting      = httpx.CodeSandboxSnapshotting
	CodeSnapshotNotFound         = httpx.CodeSnapshotNotFound
	CodeSandboxNotResumable      = httpx.CodeSandboxNotResumable
	CodeSandboxNotReady          = httpx.CodeSandboxNotReady
	CodeCommandNotFinished       = httpx.CodeCommandNotFinished
	CodeUnsupportedParameter     = httpx.CodeUnsupportedParameter
	CodeSandboxExists            = httpx.CodeSandboxExists
	CodeCommandNotFound          = httpx.CodeCommandNotFound
	CodePathEscapesBase          = httpx.CodePathEscapesBase
	CodeUnauthorized             = httpx.CodeUnauthorized
	CodeFileNotFound             = httpx.CodeFileNotFound
	CodeGuestCommandFailed       = httpx.CodeGuestCommandFailed
	CodeCommandStdinUnavailable  = httpx.CodeCommandStdinUnavailable
	CodeSandboxCapacityExhausted = httpx.CodeSandboxCapacityExhausted

	CodeUnknownImage         = httpx.CodeUnknownImage
	CodeUnsupportedImageArch = httpx.CodeUnsupportedImageArch
	CodeInvalidImage         = httpx.CodeInvalidImage
)

// StatusForCode is httpx.StatusForCode: the one place a code acquires a status.
func StatusForCode(code string) int { return httpx.StatusForCode(code) }

// LoadImageMap is views.LoadImageMap: the table the binary hands to its server.
func LoadImageMap(path string) (views.ImageMapSource, error) {
	m, err := views.LoadImageMap(path)
	if err != nil {
		return views.ImageMapSource{}, err
	}
	return m, nil
}

// ImageMapSource is views.ImageMapSource.
type ImageMapSource = views.ImageMapSource

// The wire bodies, re-exported from dto.
type (
	// CreateSandboxResponse is dto.CreateSandboxResponse.
	CreateSandboxResponse = dto.CreateSandboxResponse
	// SandboxAndSessionResponse is dto.SandboxAndSessionResponse.
	SandboxAndSessionResponse = dto.SandboxAndSessionResponse
	// SandboxDTO is dto.SandboxDTO.
	SandboxDTO = dto.SandboxDTO
	// SessionDTO is dto.SessionDTO.
	SessionDTO = dto.SessionDTO
	// SnapshotDTO is dto.SnapshotDTO.
	SnapshotDTO = dto.SnapshotDTO
	// CreateSnapshotResponse is dto.CreateSnapshotResponse.
	CreateSnapshotResponse = dto.CreateSnapshotResponse
	// SnapshotResponse is dto.SnapshotResponse.
	SnapshotResponse = dto.SnapshotResponse
	// SnapshotsResponse is dto.SnapshotsResponse.
	SnapshotsResponse = dto.SnapshotsResponse
	// RouteDTO is dto.RouteDTO.
	RouteDTO = dto.RouteDTO
	// CommandDTO is dto.CommandDTO.
	CommandDTO = dto.CommandDTO
	// CommandResponse is dto.CommandResponse.
	CommandResponse = dto.CommandResponse
	// CommandStdinResponse is dto.CommandStdinResponse.
	CommandStdinResponse = dto.CommandStdinResponse
	// SessionResponse is dto.SessionResponse.
	SessionResponse = dto.SessionResponse
	// SandboxListResponse is dto.SandboxListResponse.
	SandboxListResponse = dto.SandboxListResponse
	// CursorPagination is dto.CursorPagination.
	CursorPagination = dto.CursorPagination
)

// The command-record view, re-exported from handlers so the white-box suite can
// keep spelling it here.
type (
	// RecordView is handlers.RecordView.
	RecordView = handlers.RecordView
	// CommandIDs is handlers.CommandIDs.
	CommandIDs = handlers.CommandIDs
)
