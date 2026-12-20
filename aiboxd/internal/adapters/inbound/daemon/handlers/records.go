package handlers

import (
	"errors"
	"sort"
	"sync"

	cmdp "aiboxd/internal/domain/command"

	"aiboxd/internal/adapters/inbound/daemon/dto"
	"aiboxd/internal/adapters/inbound/daemon/httpx"
)

// The adapter's half of the command registry: how a slice record is rendered on
// the wire.
//
// The split is deliberate. internal/domain/command owns the DECISION (the replay, the
// exit code, the terminal failure, which offset was already delivered); this file
// owns the SHAPE the pinned SDK parses. A record that carried the wire DTO, or a
// ledger that built an APIError, would put the adapter's vocabulary inside the
// slice and the two could not be changed independently.

// errorRecord renders an APIError as the SDK's in-band error record.
func errorRecord(apiErr *httpx.APIError) dto.LogErrorDTO {
	return dto.LogErrorDTO{
		Stream: "error",
		Data:   dto.LogErrorEntry{Code: apiErr.Err.Code, Message: apiErr.Err.Message},
	}
}

// errorRecordFor renders a slice failure as the same in-band record. The slice
// carries the CODE and the MESSAGE (which is all the SDK matches on); the status
// is not part of a stream record, so nothing is lost by not carrying one.
func errorRecordFor(f *cmdp.Failure) dto.LogErrorDTO {
	if f == nil {
		return dto.LogErrorDTO{Stream: "error", Data: dto.LogErrorEntry{}}
	}
	return dto.LogErrorDTO{Stream: "error", Data: dto.LogErrorEntry{Code: f.Code, Message: f.Message}}
}

// failureFor is the slice-side value for an APIError this adapter raised. The
// record keeps it so a later finish marker answers with the reason the exit code
// never arrived, in the code the SDK branches on.
func failureFor(apiErr *httpx.APIError) *cmdp.Failure {
	if apiErr == nil {
		return nil
	}
	return &cmdp.Failure{Code: apiErr.Err.Code, Message: apiErr.Err.Message}
}

// recordDTO returns the metadata the record was created from.
//
// A record is always minted through Put, so a miss is a bug rather than a
// state: the zero DTO keeps a mis-keyed read from panicking in a handler that has
// already written a status line.
func (d *Deps) recordDTO(rec *cmdp.CommandRecord) dto.CommandDTO {
	cmd, ok := d.Records.Get(rec)
	if !ok {
		return dto.CommandDTO{}
	}
	return cmd
}

// RecordView is the CommandDTO each slice record was created from.
//
// The registry records what a replay and a finish marker need (the replay, the
// exit code, a terminal failure); the METADATA the client already knows is the
// adapter's, and it stays here. A record carrying a CommandDTO would put an HTTP
// DTO inside the command slice, which is the coupling the split exists to delete.
//
// A record is minted exactly once and never replaced — a re-fired command id is a
// new record — so its pointer is a stable key.
type RecordView struct {
	mu sync.Mutex
	m  map[*cmdp.CommandRecord]dto.CommandDTO
}

// NewRecordView returns an empty record view.
func NewRecordView() *RecordView {
	return &RecordView{m: map[*cmdp.CommandRecord]dto.CommandDTO{}}
}

// Put remembers the DTO a record was created from.
func (v *RecordView) Put(rec *cmdp.CommandRecord, cmd dto.CommandDTO) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.m[rec] = cmd
}

// Get returns the DTO the record was created from.
func (v *RecordView) Get(rec *cmdp.CommandRecord) (dto.CommandDTO, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	cmd, ok := v.m[rec]
	return cmd, ok
}

// DTOOf returns the wire metadata a record was created from. A record always
// has one: it is stored at creation, before the record is reachable through
// the registry.
func (v *RecordView) DTOOf(rec *cmdp.CommandRecord) dto.CommandDTO {
	cmd, _ := v.Get(rec)
	return cmd
}

// IDs returns the command ids this view has recorded, sorted. It is the read
// side of the metadata map, for a caller that needs to name a record without
// having kept the pointer it was stored under.
func (v *RecordView) IDs() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := make([]string, 0, len(v.m))
	for _, cmd := range v.m {
		out = append(out, cmd.ID)
	}
	sort.Strings(out)
	return out
}

// RecordFor returns the record minted for one command id, or nil.
func (v *RecordView) RecordFor(commandID string) *cmdp.CommandRecord {
	v.mu.Lock()
	defer v.mu.Unlock()
	for rec, cmd := range v.m {
		if cmd.ID == commandID {
			return rec
		}
	}
	return nil
}

// apiErrorFor is the envelope for a failure the slice recorded. The status comes
// from the SAME table every other refusal uses (httpx.StatusForCode), so a
// record's terminal reason is rendered exactly like the response it would have
// been had the command failed synchronously.
func apiErrorFor(f *cmdp.Failure) *httpx.APIError {
	if f == nil {
		return nil
	}
	return httpx.Errorf(f.Code, "%s", f.Message)
}

// stdinError maps the ledger's refusals onto the wire pairs the SDK branches on.
//
// The mapping lives here, not in the slice: the ledger states WHAT was refused
// (an offset that names no position, or a pipe that is done), and the adapter
// owns which status and code say it. pipe-stdin.js:93-97 treats
// (400, command_stdin_unavailable) as "stop piping", which is the whole reason
// the code is distinct from a plain bad_request.
func stdinError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, cmdp.ErrStdinUnavailable):
		return httpx.Errorf(httpx.CodeCommandStdinUnavailable, "%s", err)
	case errors.Is(err, cmdp.ErrBadStdinOffset):
		return httpx.Errorf(httpx.CodeBadRequest, "%s", err)
	default:
		return httpx.Errorf(httpx.CodeBadRequest, "%s", err)
	}
}
