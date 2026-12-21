// Package backend is the CLI-side facade for the backend choice: it translates
// parsed options into wiring.RealConfig, delegates construction to
// composition/wiring, and holds the CLI-only demo, preflight and startup sweep.
//
// It is no longer the ONLY command-side package that names the concrete
// adapters: internal/composition/wiring owns backend selection and adapter
// construction, so every other verb package can stay ignorant of which
// implementation runs.
package backend

import "aiboxd/internal/composition/wiring"

// Adapters is the port set one backend wires before it is assembled into the
// application's Deps. It is an ALIAS of the composition root's type so there is
// one definition of the set: the daemon and the resume-spike build the same
// struct, and a field added to one is added to both.
type Adapters = wiring.Adapters
