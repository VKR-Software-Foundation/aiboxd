package handlers

import (
	"net/http"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/handlers/command"
	"aiboxd/internal/adapters/inbound/daemon/handlers/sandbox"
	"aiboxd/internal/adapters/inbound/daemon/handlers/shared"
	"aiboxd/internal/adapters/inbound/daemon/handlers/snapshot"
	"aiboxd/internal/adapters/inbound/daemon/views"
	"aiboxd/internal/domain/session"
	domainsnapshot "aiboxd/internal/domain/snapshot"
)

// The wire exports the root package spells: aliases and forwarders onto the
// feature packages, not second implementations.

// Defaults for the wire fields a client may omit.
const (
	DefaultRegion    = shared.DefaultRegion
	DefaultCwd       = shared.DefaultCwd
	DefaultTimeoutMS = shared.DefaultTimeoutMS
)

// CreateError maps a create use case error to the client-facing one.
func CreateError(name string, err error) error { return sandbox.CreateError(name, err) }

// StopError maps a stop use case error to the client-facing one.
func StopError(err error, sessionID string) error { return shared.StopError(err, sessionID) }

// SnapshotDTOFor renders the wire snapshot for snap.
func SnapshotDTOFor(snap domainsnapshot.Snapshot) dto.SnapshotDTO {
	return snapshot.SnapshotDTOFor(snap)
}

// SessionViewData reads the view fields the ended-session catalogue copies into
// a record, degrading a missing view the same way the list and get routes do.
func SessionViewData(store *views.Store, id string) session.ViewData {
	v, ok := store.Get(id)
	if !ok {
		v = shared.DegradedView(views.NowMillis())
	}
	return session.ViewData{
		Region:           v.Region,
		Timeout:          v.Timeout,
		Cwd:              v.Cwd,
		RequestedAt:      v.RequestedAt,
		CreatedAt:        v.CreatedAt,
		UpdatedAt:        v.UpdatedAt,
		ProjectID:        v.ProjectID,
		SourceSnapshotID: v.SourceSnapshotID,
	}
}

// WriteNDJSON writes one NDJSON record and flushes it.
func WriteNDJSON(w http.ResponseWriter, f http.Flusher, v any) error {
	return shared.WriteNDJSON(w, f, v)
}

// The command-record view, re-exported from the command feature.
type (
	// RecordView is command.RecordView.
	RecordView = command.RecordView
	// CommandIDs is command.CommandIDs.
	CommandIDs = command.CommandIDs
)

// NewRecordView returns an empty record view.
func NewRecordView() *RecordView { return command.NewRecordView() }
