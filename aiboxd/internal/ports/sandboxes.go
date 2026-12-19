package ports

// SandboxCounter reports how many sandboxes are live right now.
//
// It is the ONE fact admission needs, and it is a port rather than a method on the
// repository type because the use case must not depend on a concrete store: the
// question "how many are live" has the same answer for an in-process map and for a
// future durable catalogue, and the admission rule is written against the question.
//
// It is deliberately NOT "list them and count": admission runs on every create, and
// materialising every aggregate to count them would make the cheapest operation the
// most expensive one.
//
// A counter of 0 is a real answer (no sandbox is live), not an unknown. There is no
// "unknown" return: an implementation that cannot answer must not exist, which is
// why app.Deps refuses a nil one at wiring.
type SandboxCounter interface {
	// Live returns the number of sandboxes currently held.
	Live() int
}
