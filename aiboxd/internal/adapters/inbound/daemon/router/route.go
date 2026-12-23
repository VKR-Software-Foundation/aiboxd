package router

import (
	"net/http"
	"strings"

	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// Route is one entry in the table: the exact method and path pattern, with
// {param} segments, plus the handler that answers it.
type Route[D any] struct {
	Method  string
	Pattern string
	// Bind builds this route's handler from the server's dependencies. It is
	// nil only when the route is deliberately not served: a route is either
	// bound to a real handler or has none, and having two ways to express
	// "served" would let a route drift between them.
	Bind func(*D) httpx.HandlerFunc
	// handler is nil when the route is registered but deliberately not served.
	// That is the ONLY thing that makes a route 501, so "known but refused" is
	// represented structurally rather than by a string compare.
	handler httpx.HandlerFunc
	// FS marks a route whose body is a guest file-system payload rather than a
	// JSON request. It is set in the route table (router_routes.go) and is the
	// ONLY source IsFsRoute reads: adding a fourth fs route is one table entry
	// with FS: true, never a second path-segment match.
	FS bool
}

// Status is what a request to this route answers when no handler is attached.
func (rt Route[D]) Status() int {
	if rt.handler == nil {
		return http.StatusNotImplemented
	}
	return http.StatusOK
}

// IsFsRoute reports whether this route's body is a guest file-system payload
// rather than a JSON request.
//
// The fs routes are the only ones whose body is not a small JSON object: fs/write
// carries a tar.gz and read/mkdir carry {path, cwd}. They own their size bounds
// in the handler (guestfs.MaxBody, fsRequestMaxBytes), so the router must not
// impose the JSON RequestBodyMaxBytes on them. The route table is the single
// source of this fact: IsFsRoute reads the FS field rather than matching path
// segments, so a route added to the table with FS: true cannot drift from the
// cap and deadline applied here.
func (rt Route[D]) IsFsRoute() bool {
	return rt.FS
}

// Segments splits a pattern into its literal and parameter parts.
func (rt Route[D]) Segments() []string {
	return strings.Split(strings.Trim(rt.Pattern, "/"), "/")
}
