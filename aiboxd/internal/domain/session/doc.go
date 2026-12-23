// Package session records the sessions a sandbox has finished serving.
//
// The sandbox aggregate advances its session epoch when a stopped sandbox is
// resumed; the epoch that ended is a session the client can still name, and the
// SDK's listSessions returns both that history and the session running now.
// This slice owns the catalogue of those ended sessions: it observes the sandbox
// repo, appends one record per epoch advance, and exposes the records in a
// deterministic order for the list route and for persistence.
//
// It imports only the sandbox aggregate it observes and its own layers; the
// adapter that persists the catalogue and the route that renders it live above
// it.
package session
