package daemon

import (
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/router"
)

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
func routes() []router.Route[deps] {
	return []router.Route[deps]{
		// POST /v3/sandboxes — create (capture.jsonl:1).
		{Method: http.MethodPost, Pattern: "/v3/sandboxes", Bind: (*deps).BindCreate},

		// GET /v2/sandboxes — list (capture.jsonl:25, query key `project`).
		{Method: http.MethodGet, Pattern: "/v2/sandboxes", Bind: (*deps).BindList},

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
		{Method: http.MethodPost, Pattern: "/v2/sandboxes/sessions/{sessionID}/snapshot", Bind: (*deps).BindSnapshotSession},

		// GET /v2/sandboxes/sessions — session history list (api-client.js:348-360).
		// Like the snapshot routes it is three segments, so it must stay above
		// GET /v2/sandboxes/{name}; TestSessionListRouteNotShadowedByNameRoute
		// walks the dispatcher and fails if it resolves elsewhere.
		{Method: http.MethodGet, Pattern: "/v2/sandboxes/sessions", Bind: (*deps).BindListSessions},

		// GET /v2/sandboxes/snapshots — list (api-client.js:602-605).
		{Method: http.MethodGet, Pattern: "/v2/sandboxes/snapshots", Bind: (*deps).BindSnapshotList},

		// GET and DELETE /v2/sandboxes/snapshots/{snapshotID}
		// (api-client.js:595-605). Neither is wrapped by withResume, so their
		// 410 is snapshot_not_found and nothing retries it.
		{Method: http.MethodGet, Pattern: "/v2/sandboxes/snapshots/{snapshotID}", Bind: (*deps).BindSnapshotGet},
		{Method: http.MethodDelete, Pattern: "/v2/sandboxes/snapshots/{snapshotID}", Bind: (*deps).BindSnapshotDelete},

		// DELETE /v2/sandboxes/{name} — delete, with optional
		// ?deleteOrphanSnapshots=true (api-client.js:509-527). It stays below the
		// literal snapshot routes for the same reason GET {name} does: table
		// order is what keeps DELETE /v2/sandboxes/snapshots/{id} from being
		// shadowed by the name route.
		{Method: http.MethodDelete, Pattern: "/v2/sandboxes/{name}", Bind: (*deps).BindDelete},

		// GET /v2/sandboxes/{name} — get (capture.jsonl:23, query `projectId`).
		{Method: http.MethodGet, Pattern: "/v2/sandboxes/{name}", Bind: (*deps).BindGet},

		// PATCH /v2/sandboxes/{name} — update (sandbox.js:1120-1159,
		// api-client.js:633-656). No field changes the sandbox: unsupported
		// fields are refused by name and an empty/no-op body returns the full
		// current sandbox.
		{Method: http.MethodPatch, Pattern: "/v2/sandboxes/{name}", Bind: (*deps).BindUpdate},

		// POST /v2/sandboxes/{name}/fork — fork (api-client.js:199-225). The
		// sourceSandbox is the path segment, projectId/teamId ride the query,
		// and the body is the create body minus source, architecture and
		// credentials.
		{Method: http.MethodPost, Pattern: "/v2/sandboxes/{name}/fork", Bind: (*deps).BindFork},

		// POST /v2/sandboxes/sessions/{sessionID}/cmd — run command, waiting
		// (NDJSON) or detached (JSON) form (capture.jsonl:3,5,13).
		{Method: http.MethodPost, Pattern: "/v2/sandboxes/sessions/{sessionID}/cmd", Bind: (*deps).BindCommand},

		// POST .../cmd/{cmdID}/stdin — offset probe, data write, close
		// (capture.jsonl:15,17,19).
		{Method: http.MethodPost, Pattern: "/v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}/stdin", Bind: (*deps).BindCommandStdin},

		// POST .../cmd/{cmdID}/kill — explicit signal, body {signal?}, default
		// SIGTERM (api-client.js:438-444, command.js:269-277).
		{Method: http.MethodPost, Pattern: "/v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}/kill", Bind: (*deps).BindCommandKill},

		// GET .../cmd/{cmdID}?wait=true — finish marker. The SDK requests this
		// when a POST stream ended before its final line (api-client.js:278-290),
		// so the path is part of the contract even though the 13 captured
		// requests did not reach it.
		{Method: http.MethodGet, Pattern: "/v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}", Bind: (*deps).BindCommandGet},

		// GET .../cmd/{cmdID}/logs — NDJSON replay of {stream,data} lines, the
		// other half of the same recovery path (api-client.js:540-555).
		{Method: http.MethodGet, Pattern: "/v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}/logs", Bind: (*deps).BindCommandLogs},

		// POST .../fs/write — tar.gz body, x-cwd header, "{}" response
		// (capture.jsonl:7-8).
		{Method: http.MethodPost, Pattern: "/v2/sandboxes/sessions/{sessionID}/fs/write", Bind: (*deps).BindFsWrite, FS: true},

		// POST .../fs/read — body {path, cwd}, response application/octet-stream
		// with the raw bytes, 404 for a missing file (capture.jsonl:9-10,
		// api-client.js:410-437).
		{Method: http.MethodPost, Pattern: "/v2/sandboxes/sessions/{sessionID}/fs/read", Bind: (*deps).BindFsRead, FS: true},

		// POST .../fs/mkdir — body {path, cwd}, "{}" response
		// (capture.jsonl:11-12, api-client.js:338-347).
		{Method: http.MethodPost, Pattern: "/v2/sandboxes/sessions/{sessionID}/fs/mkdir", Bind: (*deps).BindFsMkdir, FS: true},

		// POST .../stop — bodyless, content-length 0 (capture.jsonl:21). The
		// response carries ONLY {"session": {...}} (capture.jsonl:22): no
		// sandbox and no routes, unlike the create/get body.
		{Method: http.MethodPost, Pattern: "/v2/sandboxes/sessions/{sessionID}/stop", Bind: (*deps).BindStop},

		// POST .../extend-timeout and .../network-policy — fired by
		// Sandbox.update() BEFORE the PATCH when the session is live
		// (sandbox.js:1128-1136). Neither capability exists here, so both
		// answer a typed 400 unsupported_parameter instead of a generic 404.
		{Method: http.MethodPost, Pattern: "/v2/sandboxes/sessions/{sessionID}/extend-timeout", Bind: (*deps).BindExtendTimeout},
		{Method: http.MethodPost, Pattern: "/v2/sandboxes/sessions/{sessionID}/network-policy", Bind: (*deps).BindSessionNetworkPolicy},

		// POST .../interactive — body {}, response {url, token}
		// (api-client.js:331-337). The url names a real, dialable WebSocket
		// endpoint on this daemon; the PTY itself is not implemented yet.
		{Method: http.MethodPost, Pattern: "/v2/sandboxes/sessions/{sessionID}/interactive", Bind: (*deps).BindOpenInteractive},

		// GET .../interactive/ws — the WebSocket endpoint the interactive url
		// names: real RFC 6455 upgrade, then a truthful not-implemented close.
		{Method: http.MethodGet, Pattern: "/v2/sandboxes/sessions/{sessionID}/interactive/ws", Bind: (*deps).BindInteractiveWS},
	}
}
