package client

import (
	"aiboxd/internal/adapters/outbound/client/command"
	"aiboxd/internal/adapters/outbound/client/files"
	"aiboxd/internal/adapters/outbound/client/sandbox"
	"aiboxd/internal/adapters/outbound/client/transport"
	"aiboxd/internal/adapters/outbound/client/wire"
)

// The public surface of the client slice, re-exported as aliases so existing
// callers keep importing only this root path. Aliases (not copies) preserve type
// identity: *client.Error IS *transport.Error for errors.As/errors.Is, and
// client.Sandbox IS sandbox.Sandbox for every field and method.
type (
	// Sandbox is one sandbox as the wire describes it.
	Sandbox = sandbox.Sandbox
	// SandboxSession is the session half of a sandbox read.
	SandboxSession = sandbox.SandboxSession
	// CreateRequest is the POST /v3/sandboxes body.
	CreateRequest = sandbox.CreateRequest
	// CreateSource is the wire `source` of a create.
	CreateSource = sandbox.CreateSource
	// StopResult is what a stop actually produced.
	StopResult = sandbox.StopResult
	// Snapshot is one explicit snapshot as the wire describes it.
	Snapshot = wire.Snapshot
	// Session is one session as the wire describes it.
	Session = wire.Session
	// Command is the wire command.
	Command = command.Command
	// StdinResult is the POST .../cmd/{id}/stdin answer.
	StdinResult = command.StdinResult
	// StdinOptions modifies Stdin.
	StdinOptions = command.StdinOptions
	// File is one entry of a WriteFiles upload.
	File = files.File
	// Error is a failure the daemon reported, or one this client inferred.
	Error = transport.Error
)

const (
	// DefaultTimeout is how long one non-streaming request may take.
	DefaultTimeout = transport.DefaultTimeout
	// CodeUnauthorized is what a request with the wrong credential gets.
	CodeUnauthorized = transport.CodeUnauthorized
	// CodeSandboxStopped is the 410 for a sandbox whose guest is gone.
	CodeSandboxStopped = transport.CodeSandboxStopped
	// CodeCommandNotFinished is the 409 the finish marker answers while the
	// command still runs.
	CodeCommandNotFinished = transport.CodeCommandNotFinished
	// CodeSnapshotNotFound is the 410 for a missing or already-deleted snapshot.
	CodeSnapshotNotFound = transport.CodeSnapshotNotFound
	// StdinChunkBytes is how much stdin one POST carries.
	StdinChunkBytes = command.StdinChunkBytes
	// StatusRunning is the wire status of a booting or ready sandbox.
	StatusRunning = sandbox.StatusRunning
)
