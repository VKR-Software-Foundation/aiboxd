package ports

import (
	"errors"
	"fmt"
)

// ErrMisconfigured is the wiring-fault sentinel the guestfs slice raises. It is a
// DISTINCT value by decision: a slice reports what IT was handed, and a caller
// matching on the guestfs half must not silently match another slice's failure.
var ErrMisconfigured = errors.New("guestfs misconfigured")

// Deps is everything the guestfs slice needs, injected once at wiring time.
//
// The per-request exec seam is NOT here: resolving a session to a machine and
// mapping a channel failure are the adapter's jobs, so each read/mkdir call
// supplies its own Exec. What the slice keeps between requests is the staging
// name source, which owns the sequence that keeps concurrent writes apart.
type Deps struct {
	// Staging mints a fresh staging path per write. Required.
	Staging StagingNameSource
}

// Validate refuses a wiring that cannot serve a request.
func (d Deps) Validate() error {
	if d.Staging == nil {
		return fmt.Errorf("%w: Staging is nil", ErrMisconfigured)
	}
	return nil
}
