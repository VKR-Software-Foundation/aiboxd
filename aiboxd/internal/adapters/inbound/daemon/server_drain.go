package daemon

import "context"

// Drain waits for all tracked detached command stream work to finish, or
// returns ctx.Err() if ctx is done first.
//
// The work is the background drains the command handlers hand off: detached
// commands and streams whose client disconnected or whose body write failed.
// Shutdown calls this after http.Server.Shutdown so a command that was already
// answered 200 still gets its Finish/Close recorded before the daemon exits,
// bounded by the caller's shutdown context so a wedged guest stream cannot hang
// shutdown indefinitely.
func (s *Server) Drain(ctx context.Context) error {
	return s.deps.Drain(ctx)
}
