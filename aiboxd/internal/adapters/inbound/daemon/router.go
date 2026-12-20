package daemon

import (
	"net/http"
	"strings"

	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// The dispatcher: the route table, path matching, and the ordering that makes
// the gate and the envelope structural. What a route DOES lives in the handlers
// subpackage; what an error looks like lives in httpx.

// route is one entry in the table: the exact method and path pattern, with
// {param} segments, plus the handler that answers it.
type route struct {
	method  string
	pattern string
	// handler is nil when the route is registered but deliberately not served.
	// That is the ONLY thing that makes a route 501, so "known but refused" is
	// represented structurally rather than by a string compare.
	handler httpx.HandlerFunc
	// bind builds this route's handler from the server's dependencies. It is
	// nil only when handler is nil: a route is either bound to a real handler
	// or has none, and having two ways to express "served" would let a route
	// drift between them.
	bind func(*Server) httpx.HandlerFunc
}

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
	// An empty configured token makes every request fail here (httpx.Authorize),
	// so a Server that was never given one is closed rather than open.
	if err := httpx.Authorize(s.token, r); err != nil {
		httpx.WriteError(w, err)
		return
	}

	p, rt, err := s.lookup(r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	if rt.handler == nil {
		// Registered and deliberately not served. 501, never the generic 404:
		// "we know this route and refuse it" must never look like "this URL is
		// wrong", because those are different client bugs with different fixes.
		httpx.WriteError(w, httpx.Errorf(httpx.CodeNotImplemented, "%s %s is registered but not served yet", r.Method, rt.pattern))
		return
	}
	// The JSON API's bodies are small; requestBodyMaxBytes bounds them, so a
	// route added later cannot inherit httpx.DecodeJSON's unbounded read. It is
	// applied AFTER authorization and route resolution so an unauthenticated or
	// unroutable request keeps its 401/404 answer regardless of body size, and it
	// is a hard transport bound (http.MaxBytesReader): the body is refused as it
	// is read rather than buffered and then rejected, which is what makes the
	// bound also a memory bound.
	//
	// The fs routes are NOT JSON and carry their own, much larger bounds: a
	// tar.gz upload serves guestfs.MaxBody (handlers/fs.go, a 256 MiB ceiling)
	// and read/mkdir serve fsRequestMaxBytes (handlers/fs_read_mkdir.go). This
	// cap would truncate a valid archive far below what the handler accepts, so it
	// is the handler, not the router, that must own the fs bound.
	if r.Body != nil && !rt.isFsRoute() {
		r.Body = http.MaxBytesReader(w, r.Body, requestBodyMaxBytes)
	}
	if err := rt.handler(w, r, p); err != nil {
		httpx.WriteError(w, err)
	}
}

// lookup resolves a request to a route and its params, or returns the error the
// client should receive.
func (s *Server) lookup(r *http.Request) (httpx.Params, route, error) {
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
		return nil, route{}, httpx.Errorf(httpx.CodeMethodNotAllowed, "%s is not allowed on %s", r.Method, pathOnly)
	}
	return nil, route{}, httpx.Errorf(httpx.CodeNotFound, "no route for %s %s", r.Method, pathOnly)
}

// matchPath reports whether a pattern matches a request path, and captures
// {param} segments. A trailing slash is significant: the SDK never sends one.
func matchPath(pattern []string, path string) (httpx.Params, bool) {
	got := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(got) != len(pattern) {
		return nil, false
	}
	var p httpx.Params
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
				p = httpx.Params{}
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
