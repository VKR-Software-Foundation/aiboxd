package daemon

import (
	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/handlers"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
	"aiboxd/internal/adapters/inbound/daemon/views"
)

// Error envelope, re-exported from httpx so the wire tests can keep their
// historical spelling.
type (
	// APIError is httpx.APIError.
	APIError = httpx.APIError
	// ErrorBody is httpx.ErrorBody.
	ErrorBody = httpx.ErrorBody
	// DisagreementError is httpx.DisagreementError.
	DisagreementError = httpx.DisagreementError
)

// HandlerFunc is httpx.HandlerFunc: the signature every route is served by.
type HandlerFunc = httpx.HandlerFunc

// Params is httpx.Params: the matched path parameters.
type Params = httpx.Params

// The stable error codes, re-exported from httpx.
const (
	CodeNotFound         = httpx.CodeNotFound
	CodeNotImplemented   = httpx.CodeNotImplemented
	CodeBadRequest       = httpx.CodeBadRequest
	CodeMethodNotAllowed = httpx.CodeMethodNotAllowed
	CodeInternal         = httpx.CodeInternal

	CodeSandboxNotFound          = httpx.CodeSandboxNotFound
	CodeSandboxStopped           = httpx.CodeSandboxStopped
	CodeSandboxStopping          = httpx.CodeSandboxStopping
	CodeSandboxSnapshotting      = httpx.CodeSandboxSnapshotting
	CodeSnapshotNotFound         = httpx.CodeSnapshotNotFound
	CodeSandboxNotResumable      = httpx.CodeSandboxNotResumable
	CodeSandboxNotReady          = httpx.CodeSandboxNotReady
	CodeCommandNotFinished       = httpx.CodeCommandNotFinished
	CodeUnsupportedParameter     = httpx.CodeUnsupportedParameter
	CodeSandboxExists            = httpx.CodeSandboxExists
	CodeCommandNotFound          = httpx.CodeCommandNotFound
	CodePathEscapesBase          = httpx.CodePathEscapesBase
	CodeUnauthorized             = httpx.CodeUnauthorized
	CodeFileNotFound             = httpx.CodeFileNotFound
	CodeGuestCommandFailed       = httpx.CodeGuestCommandFailed
	CodeCommandStdinUnavailable  = httpx.CodeCommandStdinUnavailable
	CodeSandboxCapacityExhausted = httpx.CodeSandboxCapacityExhausted

	CodeUnknownImage         = httpx.CodeUnknownImage
	CodeUnsupportedImageArch = httpx.CodeUnsupportedImageArch
	CodeInvalidImage         = httpx.CodeInvalidImage
)

// StatusForCode is httpx.StatusForCode: the one place a code acquires a status.
func StatusForCode(code string) int { return httpx.StatusForCode(code) }

// LoadImageMap is views.LoadImageMap: the table the binary hands to its server.
func LoadImageMap(path string) (views.ImageMapSource, error) {
	m, err := views.LoadImageMap(path)
	if err != nil {
		return views.ImageMapSource{}, err
	}
	return m, nil
}

// ImageMapSource is views.ImageMapSource.
type ImageMapSource = views.ImageMapSource

// The wire bodies, re-exported from dto.
type (
	// CreateSandboxResponse is dto.CreateSandboxResponse.
	CreateSandboxResponse = dto.CreateSandboxResponse
	// SandboxAndSessionResponse is dto.SandboxAndSessionResponse.
	SandboxAndSessionResponse = dto.SandboxAndSessionResponse
	// SandboxDTO is dto.SandboxDTO.
	SandboxDTO = dto.SandboxDTO
	// SessionDTO is dto.SessionDTO.
	SessionDTO = dto.SessionDTO
	// SnapshotDTO is dto.SnapshotDTO.
	SnapshotDTO = dto.SnapshotDTO
	// CreateSnapshotResponse is dto.CreateSnapshotResponse.
	CreateSnapshotResponse = dto.CreateSnapshotResponse
	// SnapshotResponse is dto.SnapshotResponse.
	SnapshotResponse = dto.SnapshotResponse
	// SnapshotsResponse is dto.SnapshotsResponse.
	SnapshotsResponse = dto.SnapshotsResponse
	// RouteDTO is dto.RouteDTO.
	RouteDTO = dto.RouteDTO
	// CommandDTO is dto.CommandDTO.
	CommandDTO = dto.CommandDTO
	// CommandResponse is dto.CommandResponse.
	CommandResponse = dto.CommandResponse
	// CommandStdinResponse is dto.CommandStdinResponse.
	CommandStdinResponse = dto.CommandStdinResponse
	// SessionResponse is dto.SessionResponse.
	SessionResponse = dto.SessionResponse
	// SandboxListResponse is dto.SandboxListResponse.
	SandboxListResponse = dto.SandboxListResponse
	// CursorPagination is dto.CursorPagination.
	CursorPagination = dto.CursorPagination
)

// The command-record view, re-exported from handlers so the white-box suite can
// keep spelling it here.
type (
	// RecordView is handlers.RecordView.
	RecordView = handlers.RecordView
	// CommandIDs is handlers.CommandIDs.
	CommandIDs = handlers.CommandIDs
)
