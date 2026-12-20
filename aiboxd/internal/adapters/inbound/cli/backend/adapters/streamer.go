package adapters

import (
	"aiboxd/internal/composition/wiring"
	"aiboxd/internal/testkit/fake"
)

// This file is the SCRIPTED STREAMER the fake backend hands to the command slice.
//
// It is separate because it is the fake's one scriptable behaviour, and keeping it
// away from the wiring makes the real backend's nil Stream obvious.

// newScriptedStreamer returns the fake streamer the binary serves with, primed
// with a fixed two-step SCRIPT.
//
// It is a scripted double, NOT a shell. The fake never looks at the command it
// is handed: it pops the next step and reports what that step says. Two steps
// are enough for the conformance driver to observe a zero exit and a non-zero
// one through the real SDK, which is exactly why the script exists — a single
// constant exit code (the old wiring) reports exitCode=0 for a command that
// should fail. The steps:
//
//  1. stdout "hello\n", exit 0   (the driver's `echo hello`)
//  2. stdout "",       exit 7    (the driver's `sh -c 'exit 7'`)
//
// A third Start repeats the last step, so a driver that runs more commands than
// are scripted still terminates with a non-zero code rather than hanging.
//
// The step content is NOT keyed by command name on purpose. A name-keyed map
// would need an entry for every command a driver might send and would silently
// fall back to some default for the rest; a queue is deterministic for the
// sequential driver this binary is proven against, and it teaches the fake
// nothing about shell syntax.
func newScriptedStreamer(rec *fake.Recorder) *fake.Streamer {
	return wiring.NewScriptedStreamer(rec)
}
