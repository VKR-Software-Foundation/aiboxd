package handlers

import "aiboxd/internal/adapters/inbound/daemon/httpx"

// The route bindings: every table row names a method here rather than closing
// over the wiring inside the literal. The root package builds the table; these
// methods are what it binds, so a row's method name is the whole of the coupling
// between the dispatcher and the route it serves.

// BindCreate binds POST /v3/sandboxes (create).
func (d *Deps) BindCreate() httpx.HandlerFunc { return d.handleCreate }

// BindGet binds GET /v2/sandboxes/{name} (get, and ?resume=true).
func (d *Deps) BindGet() httpx.HandlerFunc { return d.handleGet }

// BindList binds GET /v2/sandboxes (list).
func (d *Deps) BindList() httpx.HandlerFunc { return d.handleList }

// BindStop binds POST .../sessions/{sessionID}/stop.
func (d *Deps) BindStop() httpx.HandlerFunc { return d.handleStop }

// BindCommand binds POST .../sessions/{sessionID}/cmd.
func (d *Deps) BindCommand() httpx.HandlerFunc { return d.handleCommand }

// BindCommandGet binds GET .../cmd/{cmdID} (the finish marker).
func (d *Deps) BindCommandGet() httpx.HandlerFunc { return d.handleCommandGet }

// BindCommandLogs binds GET .../cmd/{cmdID}/logs (the NDJSON replay).
func (d *Deps) BindCommandLogs() httpx.HandlerFunc { return d.handleCommandLogs }

// BindCommandStdin binds POST .../cmd/{cmdID}/stdin.
func (d *Deps) BindCommandStdin() httpx.HandlerFunc { return d.handleCommandStdin }

// BindSnapshotSession binds POST .../sessions/{sessionID}/snapshot.
func (d *Deps) BindSnapshotSession() httpx.HandlerFunc { return d.handleSnapshotSession }

// BindSnapshotList binds GET /v2/sandboxes/snapshots.
func (d *Deps) BindSnapshotList() httpx.HandlerFunc { return d.handleSnapshotList }

// BindSnapshotGet binds GET /v2/sandboxes/snapshots/{snapshotID}.
func (d *Deps) BindSnapshotGet() httpx.HandlerFunc { return d.handleSnapshotGet }

// BindSnapshotDelete binds DELETE /v2/sandboxes/snapshots/{snapshotID}.
func (d *Deps) BindSnapshotDelete() httpx.HandlerFunc { return d.handleSnapshotDelete }

// BindFsWrite binds POST .../sessions/{sessionID}/fs/write.
func (d *Deps) BindFsWrite() httpx.HandlerFunc { return d.handleFsWrite }

// BindFsRead binds POST .../sessions/{sessionID}/fs/read.
func (d *Deps) BindFsRead() httpx.HandlerFunc { return d.handleFsRead }

// BindFsMkdir binds POST .../sessions/{sessionID}/fs/mkdir.
func (d *Deps) BindFsMkdir() httpx.HandlerFunc { return d.handleFsMkdir }
