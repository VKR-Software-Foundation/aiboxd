package client

import (
	"context"
	"io"

	"aiboxd/internal/adapters/outbound/client/command"
	"aiboxd/internal/adapters/outbound/client/files"
	"aiboxd/internal/adapters/outbound/client/sandbox"
	"aiboxd/internal/adapters/outbound/client/snapshot"
)

// Forwarding methods for every client verb. The behaviour and its full
// documentation live in the subpackage that owns the verb; these methods keep
// the public surface on the root import path.

// Create starts one sandbox and returns it.
func (c *Client) Create(ctx context.Context, req CreateRequest) (Sandbox, error) {
	return sandbox.Create(ctx, c.t, req)
}

// List returns every sandbox the daemon holds.
func (c *Client) List(ctx context.Context) ([]Sandbox, error) {
	return sandbox.List(ctx, c.t)
}

// Get returns one sandbox by name.
func (c *Client) Get(ctx context.Context, name string) (Sandbox, error) {
	return sandbox.Get(ctx, c.t, name)
}

// Delete removes one sandbox and returns the deleted record.
func (c *Client) Delete(ctx context.Context, name string, orphanSnapshots, force bool) (Sandbox, error) {
	return sandbox.Delete(ctx, c.t, name, orphanSnapshots, force)
}

// Stop stops the session's sandbox and returns the session.
func (c *Client) Stop(ctx context.Context, sessionID string) (Session, error) {
	return sandbox.Stop(ctx, c.t, sessionID)
}

// StopResult stops the session and returns everything the response carried.
func (c *Client) StopResult(ctx context.Context, sessionID string) (StopResult, error) {
	return sandbox.StopWithResult(ctx, c.t, sessionID)
}

// Resume boots a new session epoch for a stopped sandbox.
func (c *Client) Resume(ctx context.Context, name string) (Sandbox, bool, error) {
	return sandbox.Resume(ctx, c.t, name)
}

// Snapshot captures the session's disk as an explicit snapshot.
func (c *Client) Snapshot(ctx context.Context, sessionID string, expiration *int64) (Snapshot, Session, error) {
	return snapshot.Snapshot(ctx, c.t, sessionID, expiration)
}

// GetSnapshot returns one snapshot by id.
func (c *Client) GetSnapshot(ctx context.Context, snapshotID string) (Snapshot, error) {
	return snapshot.GetSnapshot(ctx, c.t, snapshotID)
}

// ListSnapshots returns every snapshot the daemon holds.
func (c *Client) ListSnapshots(ctx context.Context) ([]Snapshot, error) {
	return snapshot.ListSnapshots(ctx, c.t)
}

// DeleteSnapshot deletes one snapshot and returns the deleted record.
func (c *Client) DeleteSnapshot(ctx context.Context, snapshotID string) (Snapshot, error) {
	return snapshot.DeleteSnapshot(ctx, c.t, snapshotID)
}

// Exec runs argv in the session and returns the command's exit code.
func (c *Client) Exec(ctx context.Context, sessionID string, argv []string, stdout, stderr io.Writer) (int, error) {
	return command.Exec(ctx, c.t, sessionID, argv, stdout, stderr)
}

// StartDetached starts argv in the session and returns at once.
func (c *Client) StartDetached(ctx context.Context, sessionID string, argv []string, attachStdin bool) (Command, error) {
	return command.StartDetached(ctx, c.t, sessionID, argv, attachStdin)
}

// Stdin writes r into a command started with attachStdin.
func (c *Client) Stdin(ctx context.Context, sessionID, cmdID string, r io.Reader, opts StdinOptions) (StdinResult, error) {
	return command.Stdin(ctx, c.t, sessionID, cmdID, r, opts)
}

// Logs replays a command's recorded output.
func (c *Client) Logs(ctx context.Context, sessionID, cmdID string, stdout, stderr io.Writer) error {
	return command.Logs(ctx, c.t, sessionID, cmdID, stdout, stderr)
}

// LogsRaw replays a command's output verbatim.
func (c *Client) LogsRaw(ctx context.Context, sessionID, cmdID string, w io.Writer) error {
	return command.LogsRaw(ctx, c.t, sessionID, cmdID, w)
}

// WriteFiles uploads files into the session under cwd.
func (c *Client) WriteFiles(ctx context.Context, sessionID, cwd string, entries []File) error {
	return files.WriteFiles(ctx, c.t, sessionID, cwd, entries)
}

// ReadFile reads path in the session.
func (c *Client) ReadFile(ctx context.Context, sessionID, path, cwd string) (io.ReadCloser, error) {
	return files.ReadFile(ctx, c.t, sessionID, path, cwd)
}

// Mkdir creates path (and missing parents) in the session.
func (c *Client) Mkdir(ctx context.Context, sessionID, path, cwd string) error {
	return files.Mkdir(ctx, c.t, sessionID, path, cwd)
}
