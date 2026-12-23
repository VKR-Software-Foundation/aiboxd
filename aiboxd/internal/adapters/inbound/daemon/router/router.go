// Package router owns the daemon's route table shape, path matching, auth-first
// dispatch, the per-route body cap and the route-scoped read deadlines. What a
// route DOES lives in the handlers subpackage; what an error looks like lives in
// httpx.
package router

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// Server dispatches to a route table. It implements http.Handler so it can be
// mounted by the binary without a second entry point.
type Server[D any] struct {
	table []Route[D]
	// mu guards token so a live reload can replace the credential while a
	// request is being dispatched.
	mu sync.RWMutex
	// token is kept here rather than only inside deps because the DISPATCHER
	// reads it, before any route is chosen: the gate is a property of serving,
	// not of a handler.
	token string
}

// SetToken replaces the shared bearer token the dispatcher checks.
func (s *Server[D]) SetToken(token string) {
	s.mu.Lock()
	s.token = token
	s.mu.Unlock()
}

func (s *Server[D]) currentToken() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.token
}

// New builds a Server from table, binds every route that declares a Bind to
// deps, and returns it. The table is copied, so the caller's slice is not
// mutated. A route with no Bind is registered but deliberately unserved: it
// answers 501.
func New[D any](table []Route[D], deps *D, token string) *Server[D] {
	s := &Server[D]{
		table: append([]Route[D](nil), table...),
		token: token,
	}
	// Every route binds unconditionally; the handlers themselves refuse with 501
	// while their use case is nil, which keeps "not wired" and "not served"
	// distinguishable in the table.
	for i := range s.table {
		if s.table[i].Bind != nil {
			s.table[i].handler = s.table[i].Bind(deps)
		}
	}
	return s
}

// Routes returns a copy of the bound route table.
func (s *Server[D]) Routes() []Route[D] {
	return append([]Route[D](nil), s.table...)
}

func (s *Server[D]) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	if err := httpx.Authorize(s.currentToken(), r); err != nil {
		httpx.WriteError(w, err)
		return
	}

	p, rt, err := s.Lookup(r)
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	if rt.handler == nil {
		// Registered and deliberately not served. 501, never the generic 404:
		// "we know this route and refuse it" must never look like "this URL is
		// wrong", because those are different client bugs with different fixes.
		httpx.WriteError(w, httpx.Errorf(httpx.CodeNotImplemented, "%s %s is registered but not served yet", r.Method, rt.Pattern))
		return
	}
	// Route-scoped read deadline: the fs routes carry archives far larger than
	// the JSON API, so the server's global 30s ReadTimeout would cut a slow
	// 256 MiB upload short. JSON routes keep the 30s cap. Applied after auth,
	// route lookup and handler resolution so an unauthenticated or unroutable
	// request keeps its 401/404 answer without touching the deadline.
	setRouteReadDeadline(w, rt)
	// The JSON API's bodies are small; RequestBodyMaxBytes bounds them, so a
	// route added later cannot inherit httpx.DecodeJSON's unbounded read. It is
	// applied AFTER authorization and route resolution so an unauthenticated or
	// unroutable request keeps its 401/404 answer regardless of body size, and it
	// is a hard transport bound (http.MaxBytesReader): the body is refused as it
	// is read rather than buffered and then rejected, which is what makes the
	// bound also a memory bound.
	//
	// The fs routes are NOT JSON and carry their own, much larger bounds: a
	// tar.gz upload serves guestfs.MaxBody (handlers/fs/fs.go, a 256 MiB
	// ceiling) and read/mkdir serve fsRequestMaxBytes
	// (handlers/fs/fs_read_mkdir.go). This
	// cap would truncate a valid archive far below what the handler accepts, so it
	// is the handler, not the router, that must own the fs bound.
	if r.Body != nil && !rt.IsFsRoute() {
		r.Body = http.MaxBytesReader(w, r.Body, RequestBodyMaxBytes)
	}
	if err := rt.handler(w, r, p); err != nil {
		httpx.WriteError(w, err)
	}
}

// Lookup resolves a request to a route and its params, or returns the error the
// client should receive.
func (s *Server[D]) Lookup(r *http.Request) (httpx.Params, Route[D], error) {
	pathOnly := r.URL.Path

	var methodMismatch bool
	for _, rt := range s.table {
		p, ok := MatchPath(rt.Segments(), pathOnly)
		if !ok {
			continue
		}
		if rt.Method != r.Method {
			methodMismatch = true
			continue
		}
		return p, rt, nil
	}
	if methodMismatch {
		// The URL exists; this method does not. 405 rather than 404 says
		// which of the two problems it is; it is still a 4xx, so it is not
		// retried (with-retry.js:34-51 retries 429 and 5xx only).
		return nil, Route[D]{}, httpx.Errorf(httpx.CodeMethodNotAllowed, "%s is not allowed on %s", r.Method, pathOnly)
	}
	return nil, Route[D]{}, httpx.Errorf(httpx.CodeNotFound, "no route for %s %s", r.Method, pathOnly)
}

// MatchPath reports whether a pattern matches a request path, and captures
// {param} segments. A trailing slash is significant: the SDK never sends one.
func MatchPath(pattern []string, path string) (httpx.Params, bool) {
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

// RequestBodyMaxBytes bounds every request body this API decodes. 1 MiB fits the
// largest real body (an exec with argv, env and stdin framing) with room to
// spare, while a body past it is not a request any route serves. See ServeHTTP
// for where it is applied and why it is a transport bound.
const RequestBodyMaxBytes = 1 << 20

// Route-scoped body read deadlines. The JSON cap matches the server's global
// ReadTimeout (serve.go), while the fs routes get a window long enough for a
// 256 MiB archive upload.
const (
	jsonRouteReadTimeout = 30 * time.Second
	fsRouteReadTimeout   = 10 * time.Minute
)

// setRouteReadDeadline extends or keeps the connection's read deadline for the
// resolved route. ResponseController unwraps any middleware exposing Unwrap();
// ErrNotSupported is expected for test recorders and wrappers that do not
// expose the connection, and a deadline failure must not replace the response.
func setRouteReadDeadline[D any](w http.ResponseWriter, rt Route[D]) {
	timeout := jsonRouteReadTimeout
	if rt.IsFsRoute() {
		timeout = fsRouteReadTimeout
	}
	if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(timeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		// A closed connection surfaces on the next body read; the deadline is
		// a bound, not part of the response.
	}
}
