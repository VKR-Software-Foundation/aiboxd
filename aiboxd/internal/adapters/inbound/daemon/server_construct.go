package daemon

import (
	"aiboxd/internal/domain/command"
	"aiboxd/internal/domain/sandbox"

	"aiboxd/internal/adapters/inbound/daemon/handlers"
	"aiboxd/internal/adapters/inbound/daemon/views"
)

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
	deps  *handlers.Deps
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
