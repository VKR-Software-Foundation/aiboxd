// Package backend is the composition root's adapter side: it wires the concrete
// ports for a chosen backend and assembles them into the application's Deps, and
// it holds the startup checks (preflight, the artifact/jail sweep) a real backend
// must pass before it serves.
//
// It is the ONLY command-side package that names the concrete adapters
// (artifacts, firecracker, network, kata, fake) and internal/composition/wiring, so every
// other verb package can stay ignorant of which implementation runs.
package backend

import "aiboxd/internal/composition/wiring"

// Adapters is the port set one backend wires before it is assembled into the
// application's Deps. It is an ALIAS of the composition root's type so there is
// one definition of the set: the daemon and the resume-spike build the same
// struct, and a field added to one is added to both.
type Adapters = wiring.Adapters
