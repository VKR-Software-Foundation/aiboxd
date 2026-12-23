package handlers

import (
	commandh "aiboxd/internal/adapters/inbound/daemon/handlers/command"
	fsh "aiboxd/internal/adapters/inbound/daemon/handlers/fs"
	sandboxh "aiboxd/internal/adapters/inbound/daemon/handlers/sandbox"
	snapshoth "aiboxd/internal/adapters/inbound/daemon/handlers/snapshot"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// The route bindings: every table row names a method here rather than closing
// over the wiring inside the literal. The root package builds the table; these
// methods are what it binds, so a row's method name is the whole of the coupling
// between the dispatcher and the route it serves.
//
// Each method delegates to its feature package, passing the feature getter (not
// a snapshot of the wiring) so the feature reads the current Deps on every
// request.

// BindCreate binds POST /v3/sandboxes (create).
func (d *Deps) BindCreate() httpx.HandlerFunc { return sandboxh.BindCreate(d.sandboxDeps) }

// BindGet binds GET /v2/sandboxes/{name} (get, and ?resume=true).
func (d *Deps) BindGet() httpx.HandlerFunc { return sandboxh.BindGet(d.sandboxDeps) }

// BindList binds GET /v2/sandboxes (list).
func (d *Deps) BindList() httpx.HandlerFunc { return sandboxh.BindList(d.sandboxDeps) }

// BindListSessions binds GET /v2/sandboxes/sessions.
func (d *Deps) BindListSessions() httpx.HandlerFunc {
	return sandboxh.BindListSessions(d.sandboxDeps)
}

// BindDelete binds DELETE /v2/sandboxes/{name} (delete).
func (d *Deps) BindDelete() httpx.HandlerFunc { return sandboxh.BindDelete(d.sandboxDeps) }

// BindUpdate binds PATCH /v2/sandboxes/{name} (update).
func (d *Deps) BindUpdate() httpx.HandlerFunc { return sandboxh.BindUpdate(d.sandboxDeps) }

// BindFork binds POST /v2/sandboxes/{name}/fork (fork).
func (d *Deps) BindFork() httpx.HandlerFunc { return sandboxh.BindFork(d.sandboxDeps) }

// BindExtendTimeout binds POST .../sessions/{sessionID}/extend-timeout.
func (d *Deps) BindExtendTimeout() httpx.HandlerFunc {
	return sandboxh.BindExtendTimeout(d.sandboxDeps)
}

// BindSessionNetworkPolicy binds POST .../sessions/{sessionID}/network-policy.
func (d *Deps) BindSessionNetworkPolicy() httpx.HandlerFunc {
	return sandboxh.BindSessionNetworkPolicy(d.sandboxDeps)
}

// BindStop binds POST .../sessions/{sessionID}/stop.
func (d *Deps) BindStop() httpx.HandlerFunc { return sandboxh.BindStop(d.sandboxDeps) }

// BindOpenInteractive binds POST .../sessions/{sessionID}/interactive.
func (d *Deps) BindOpenInteractive() httpx.HandlerFunc {
	return sandboxh.BindOpenInteractive(d.sandboxDeps)
}

// BindInteractiveWS binds GET .../sessions/{sessionID}/interactive/ws.
func (d *Deps) BindInteractiveWS() httpx.HandlerFunc {
	return sandboxh.BindInteractiveWS(d.sandboxDeps)
}

// BindCommand binds POST .../sessions/{sessionID}/cmd.
func (d *Deps) BindCommand() httpx.HandlerFunc { return commandh.BindCommand(d.commandDeps) }

// BindCommandGet binds GET .../cmd/{cmdID} (the finish marker).
func (d *Deps) BindCommandGet() httpx.HandlerFunc { return commandh.BindCommandGet(d.commandDeps) }

// BindCommandLogs binds GET .../cmd/{cmdID}/logs (the NDJSON replay).
func (d *Deps) BindCommandLogs() httpx.HandlerFunc { return commandh.BindCommandLogs(d.commandDeps) }

// BindCommandStdin binds POST .../cmd/{cmdID}/stdin.
func (d *Deps) BindCommandStdin() httpx.HandlerFunc { return commandh.BindCommandStdin(d.commandDeps) }

// BindCommandKill binds POST .../cmd/{cmdID}/kill.
func (d *Deps) BindCommandKill() httpx.HandlerFunc { return commandh.BindCommandKill(d.commandDeps) }

// BindSnapshotSession binds POST .../sessions/{sessionID}/snapshot.
func (d *Deps) BindSnapshotSession() httpx.HandlerFunc {
	return snapshoth.BindSnapshotSession(d.snapshotDeps)
}

// BindSnapshotList binds GET /v2/sandboxes/snapshots.
func (d *Deps) BindSnapshotList() httpx.HandlerFunc {
	return snapshoth.BindSnapshotList(d.snapshotDeps)
}

// BindSnapshotGet binds GET /v2/sandboxes/snapshots/{snapshotID}.
func (d *Deps) BindSnapshotGet() httpx.HandlerFunc { return snapshoth.BindSnapshotGet(d.snapshotDeps) }

// BindSnapshotDelete binds DELETE /v2/sandboxes/snapshots/{snapshotID}.
func (d *Deps) BindSnapshotDelete() httpx.HandlerFunc {
	return snapshoth.BindSnapshotDelete(d.snapshotDeps)
}

// BindFsWrite binds POST .../sessions/{sessionID}/fs/write.
func (d *Deps) BindFsWrite() httpx.HandlerFunc { return fsh.BindFsWrite(d.fsDeps) }

// BindFsRead binds POST .../sessions/{sessionID}/fs/read.
func (d *Deps) BindFsRead() httpx.HandlerFunc { return fsh.BindFsRead(d.fsDeps) }

// BindFsMkdir binds POST .../sessions/{sessionID}/fs/mkdir.
func (d *Deps) BindFsMkdir() httpx.HandlerFunc { return fsh.BindFsMkdir(d.fsDeps) }
