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
// impose the JSON RequestBodyMaxBytes on them. The match is exact on the three
// registered fs routes rather than a substring of "/fs/": a future route that
// merely contains that segment must keep the JSON cap.
func (rt Route[D]) IsFsRoute() bool {
	if rt.Method != http.MethodPost {
		return false
	}
	segs := rt.Segments()
	if len(segs) != 6 {
		return false
	}
	return segs[0] == "v2" &&
		segs[1] == "sandboxes" &&
		segs[2] == "sessions" &&
		segs[3] == "{sessionID}" &&
		segs[4] == "fs" &&
		(segs[5] == "write" || segs[5] == "read" || segs[5] == "mkdir")
}

// Segments splits a pattern into its literal and parameter parts.
func (rt Route[D]) Segments() []string {
	return strings.Split(strings.Trim(rt.Pattern, "/"), "/")
}
