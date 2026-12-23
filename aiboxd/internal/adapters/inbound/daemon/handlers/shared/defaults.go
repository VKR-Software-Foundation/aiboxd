package shared

import (
	"aiboxd/internal/adapters/inbound/daemon/views"
	"aiboxd/internal/shared/kernel"
)

// Defaults for the wire fields a client may omit: the SDK's documented default
// where it has one, and this backend's own choice otherwise.
const (
	// DefaultRegion is the SDK's own documented default:
	// DEFAULT_SANDBOX_REGION = "iad1" (constants.js:5) and "The region to create
	// the sandbox in. Defaults to `iad1`" (sandbox.d.ts:97). It is chosen because
	// a client that omits region expects that value back.
	DefaultRegion = "iad1"
	// DefaultCwd is the directory a session serves as its cwd, and it is
	// kernel.DefaultWorkingDir rather than a literal here: internal/adapters/outbound/artifacts
	// materialises that same path inside every image it packs, and this package
	// must not import it (TestDaemonImportsOnlyItsAllowedSlices), so the one
	// value lives one layer below both. The path itself is THIS BACKEND'S
	// choice, not an observed Vercel response; kernel.DefaultWorkingDir records
	// where it comes from.
	DefaultCwd = kernel.DefaultWorkingDir
	// DefaultTimeoutMS is the timeout the driver requests (capture.jsonl:1), and
	// what this backend echoes when a create omits one.
	DefaultTimeoutMS = 60000
)

// DegradedView is the view a handler renders when the view store holds no record
// for the sandbox.
//
// A missing record does not mean the sandbox is unknown: the repo is what a
// restart restores from, and the view store is per-process bookkeeping that a
// restart empties. So a sandbox can be addressable, and answer every route, while
// nothing here remembers how it was created. Failing the request instead would
// hide a sandbox the client can still use; the honest answer is to describe it
// with what is actually known.
//
// The region, timeout and cwd are the documented defaults a create that omits
// them is given. The timestamps are the instant this view is being built, for all
// three: this process never observed the sandbox being created, so the creation
// time is not knowable, and reporting a time it can observe — plainly, as the
// same instant on every field — is preferable to inventing an earlier one.
//
// It takes only the instant, not a region: a caller that reached this function
// has already established that no recorded region exists.
//
// Everything else stays zero. In particular the project and env are recorded
// create-time input, and the list filters on the project, so a degraded view that
// guessed one would claim an attribution it has nothing to back.
func DegradedView(now int64) views.View {
	return views.View{
		Region:      DefaultRegion,
		Timeout:     DefaultTimeoutMS,
		Cwd:         DefaultCwd,
		RequestedAt: now,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
}

// The capture cannot corroborate any of the three: its responses were served by
// our own stub (FINDINGS.md:9, :27-28), so it pins SHAPES, not Vercel's VALUES.
// The cwd and region in capture.jsonl:2,24 are values we authored.
