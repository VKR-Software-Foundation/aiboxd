package daemon

import (
	"net/http"
	"strings"
)

// status is what a request to this route answers when no handler is attached.
// It is used by the root package's white-box test (export_test.go,
// TestKnownUnsupportedRouteIs501) to pin the 501 answer for an unbound row.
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
// in the handler (guestfs.MaxBody, fsRequestMaxBytes), so the router must not
// impose the JSON requestBodyMaxBytes on them. The match is exact on the three
// registered fs routes rather than a substring of "/fs/": a future route that
// merely contains that segment must keep the JSON cap.
func (rt route) isFsRoute() bool {
	if rt.method != http.MethodPost {
		return false
	}
	segs := rt.segments()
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
//     unknown query keys would reject the real client. They are read per
//     handler.
//
// Two routes are GET-reachable in the SDK beyond the captured ten: the command
// log/finish endpoints the SDK falls back to when a stream is truncated
// (api-client.js:278-290). They are registered and served by the command
// handlers (handlers/command).
func routes() []route {
	return []route{
		// POST /v3/sandboxes — create (capture.jsonl:1).
		{method: http.MethodPost, pattern: "/v3/sandboxes", bind: (*deps).BindCreate},

		// GET /v2/sandboxes — list (capture.jsonl:25, query key `project`).
		{method: http.MethodGet, pattern: "/v2/sandboxes", bind: (*deps).BindList},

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
		{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/snapshot", bind: (*deps).BindSnapshotSession},

		// GET /v2/sandboxes/snapshots — list (api-client.js:602-605).
		{method: http.MethodGet, pattern: "/v2/sandboxes/snapshots", bind: (*deps).BindSnapshotList},

		// GET and DELETE /v2/sandboxes/snapshots/{snapshotID}
		// (api-client.js:595-605). Neither is wrapped by withResume, so their
		// 410 is snapshot_not_found and nothing retries it.
		{method: http.MethodGet, pattern: "/v2/sandboxes/snapshots/{snapshotID}", bind: (*deps).BindSnapshotGet},
		{method: http.MethodDelete, pattern: "/v2/sandboxes/snapshots/{snapshotID}", bind: (*deps).BindSnapshotDelete},

		// GET /v2/sandboxes/{name} — get (capture.jsonl:23, query `projectId`).
		{method: http.MethodGet, pattern: "/v2/sandboxes/{name}", bind: (*deps).BindGet},

		// POST /v2/sandboxes/sessions/{sessionID}/cmd — run command, waiting
		// (NDJSON) or detached (JSON) form (capture.jsonl:3,5,13).
		{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/cmd", bind: (*deps).BindCommand},

		// POST .../cmd/{cmdID}/stdin — offset probe, data write, close
		// (capture.jsonl:15,17,19).
		{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}/stdin", bind: (*deps).BindCommandStdin},

		// GET .../cmd/{cmdID}?wait=true — finish marker. The SDK requests this
		// when a POST stream ended before its final line (api-client.js:278-290),
		// so the path is part of the contract even though the 13 captured
		// requests did not reach it.
		{method: http.MethodGet, pattern: "/v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}", bind: (*deps).BindCommandGet},

		// GET .../cmd/{cmdID}/logs — NDJSON replay of {stream,data} lines, the
		// other half of the same recovery path (api-client.js:540-555).
		{method: http.MethodGet, pattern: "/v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}/logs", bind: (*deps).BindCommandLogs},

		// POST .../fs/write — tar.gz body, x-cwd header, "{}" response
		// (capture.jsonl:7-8).
		{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/fs/write", bind: (*deps).BindFsWrite},

		// POST .../fs/read — body {path, cwd}, response application/octet-stream
		// with the raw bytes, 404 for a missing file (capture.jsonl:9-10,
		// api-client.js:410-437).
		{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/fs/read", bind: (*deps).BindFsRead},

		// POST .../fs/mkdir — body {path, cwd}, "{}" response
		// (capture.jsonl:11-12, api-client.js:338-347).
		{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/fs/mkdir", bind: (*deps).BindFsMkdir},

		// POST .../stop — bodyless, content-length 0 (capture.jsonl:21). The
		// response carries ONLY {"session": {...}} (capture.jsonl:22): no
		// sandbox and no routes, unlike the create/get body.
		{method: http.MethodPost, pattern: "/v2/sandboxes/sessions/{sessionID}/stop", bind: (*deps).BindStop},
	}
}
