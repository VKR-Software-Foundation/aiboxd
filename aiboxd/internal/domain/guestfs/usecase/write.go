package usecase

import "aiboxd/internal/domain/guestfs/model"

// FileWriteCommands builds the execs that install f inside the container, and
// returns the staging path they all address.
//
// Validation runs before a staging name is requested, so a refused entry does not
// consume a sequence number.
func (s *Service) FileWriteCommands(f model.GuestFile) ([]model.Command, string, error) {
	return model.FileWriteCommands(f, s.staging.Next)
}

// ChunkTmp is the staging path for one entry, minted by the service's staging
// source so two calls for the same entry never share a staging file.
func (s *Service) ChunkTmp(entry string) string {
	return s.staging.Next(entry)
}
