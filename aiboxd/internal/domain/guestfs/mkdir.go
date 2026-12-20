package guestfs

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
// Mkdir builds the command and hands it to ExecFunc; it does not run it.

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

// Mkdir creates dir in the guest and reports the guest's refusal.
//
// A non-zero exit is a REFUSAL about a path that resolved and was inside the
// sandbox, so it is a GuestFailure rather than a transport error: the caller must
// be able to say "the guest would not create this" without claiming the daemon
// broke. A 409/410/422 would invite the SDK's withResume to retry it, which is why
// this is a typed 4xx and not a state code.
func Mkdir(exec ExecFunc, dir string) error {
	if exec == nil {
		return ErrNoExec
	}
	res, err := exec(MkdirCommands(dir)[0])
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return &GuestFailure{
			Op:       "mkdir -p " + ShellQuote(dir),
			ExitCode: res.ExitCode,
			Message:  GuestFailureText(res),
		}
	}
	return nil
}
