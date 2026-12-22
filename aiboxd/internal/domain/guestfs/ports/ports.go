package ports

import "aiboxd/internal/domain/guestfs/model"

// ExecFunc runs one command in the session's guest. The adapter supplies it,
// because resolving a session to a machine and mapping a channel failure are the
// ADAPTER's jobs (it holds the session resolver and owns the codes). What guestfs
// decides is WHICH commands to run and what a non-zero exit MEANS for the file it
// was installing.
type ExecFunc = Exec

// Exec runs one command in the session's guest. It is a function type rather than
// an interface so the adapter can hand a per-request closure directly.
type Exec func(cmd model.Command) (model.ExecResult, error)

// StagingNameSource mints a fresh staging path for one entry. The store owns the
// atomic sequence, so two concurrent calls for the same entry never share a
// staging file.
type StagingNameSource interface {
	Next(entry string) string
}
