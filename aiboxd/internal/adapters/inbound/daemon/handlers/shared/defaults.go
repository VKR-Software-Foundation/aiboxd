package shared

import "aiboxd/internal/shared/kernel"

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

// The capture cannot corroborate any of the three: its responses were served by
// our own stub (FINDINGS.md:9, :27-28), so it pins SHAPES, not Vercel's VALUES.
// The cwd and region in capture.jsonl:2,24 are values we authored.
