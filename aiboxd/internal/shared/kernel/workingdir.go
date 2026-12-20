package kernel

// DefaultWorkingDir is the directory a session runs in when a command names no
// cwd, and therefore the directory every artifact must contain.
//
// It lives here because two slices need the same value and must not reference
// each other: internal/adapters/outbound/artifacts materialises it inside every image it
// packs (InGuestWorkingDir), and internal/adapters/inbound/daemon serves it as the
// session default. internal/adapters/inbound/daemon cannot import artifacts
// (TestDaemonImportsOnlyItsAllowedSlices), so the constant sits below both and each
// references it. Two literals would let the served default name a directory the
// artifact does not contain, and the SDK's default exec would then fail with
// ENOENT in the guest, far from the cause.
//
// The path itself is THIS BACKEND'S choice, not an observed Vercel value. It is
// modelled on the SDK's documented write default ("Defaults to writing to
// /vercel/sandbox unless an absolute path is specified", sandbox.d.ts:963) and
// the example on its cwd accessor (`/vercel/sandbox`, sandbox.d.ts:484-487).
// Nothing in this tree observes it; the capture's value was served by our own
// stub.
const DefaultWorkingDir = "/vercel/sandbox"
