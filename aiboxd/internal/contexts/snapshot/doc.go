// Package snapshot owns the EXPLICIT snapshot bounded context: a sandbox's
// preserved disk copied out under its own id, listed, read, deleted on request,
// and restored as the writable of a new sandbox.
//
// # What it owns
//
//   - The record (Snapshot, SnapshotStatus, SnapshotMetadata) and the in-process
//     table that decides which ids MAY be named (SnapshotRegistry).
//   - The use case that captures a running session (SnapshotService.SnapshotSession)
//     and the verbs a client reads and deletes with.
//   - The SnapshotStore port, because the disk tree it addresses is this
//     package's business and no other slice reads snapshots/<id>/.
//
// # What it does not own
//
// The lifecycle it captures FROM. A capture stops a sandbox, so the teardown
// verbs are sandbox.StopSandbox's and this package calls them; the aggregate, its
// states and the sentinels a refusal carries are internal/contexts/sandbox's. That
// direction is enforced by internal/contexts/snapshot/tests/imports_test.go.
//
// A command is NOT part of this slice: a snapshot does not execute a process in a
// guest, and internal/contexts/command is not on the allow-list.
package snapshot
