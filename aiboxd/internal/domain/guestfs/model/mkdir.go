package model

// mkdir: the idempotent directory route.
//
// # Why the rules are here and not in the adapter
//
// The route is served through the exec path — the kata protocol has no RPC that
// creates a directory — so the one decision a caller can observe is about the
// GUEST: whether an existing directory is a success or a failure. That belongs
// beside the containment rule (paths.go), not beside the JSON decoder.
//
// # Who issues the exec
//
// MkdirCommands builds the command; the use case hands it to the per-request exec
// seam and does not run it itself.

// MkdirCommands returns the command that creates dir.
//
// `mkdir -p` as one argv element per operand: -p is the CONTRACT, not a
// convenience. The SDK's mkDir is used for a directory that may already exist, and
// an EEXIST failure would turn a successful request into an error. The path is
// passed as its own argv element, never spliced into a shell string, so it cannot
// be re-interpreted.
func MkdirCommands(dir string) []Command {
	return []Command{{Path: "mkdir", Args: []string{"-p", dir}}}
}
