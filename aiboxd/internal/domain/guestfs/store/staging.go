package store

import (
	"sync/atomic"

	"aiboxd/internal/domain/guestfs/model"
)

// StagingNames makes every staging name unique to the call that requested it.
// Two concurrent FileWriteCommands calls for the same target would otherwise
// share one staging file, so one call's `: >` would truncate the other's bytes
// and their chunks would interleave before the rename.
type StagingNames struct {
	seq atomic.Uint64
}

// NewStagingNames returns a fresh staging-name sequence.
func NewStagingNames() *StagingNames {
	return &StagingNames{}
}

// Next returns the next staging path for entry.
func (s *StagingNames) Next(entry string) string {
	return model.StagingName(entry, s.seq.Add(1))
}
