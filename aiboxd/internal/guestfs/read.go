package guestfs

import "fmt"

// read: one file's bytes, served through two exec commands.
//
// # Why the rules are here and not in the adapter
//
// The route is served through the exec path — the kata protocol has no RPC that
// reads a file (agent_ttrpc.pb.go exposes CopyFile, which is write-only and rooted
// in the guest's shared dir, so it is not usable from a container). The decisions
// a caller can observe are therefore about the GUEST: that a missing file and an
// unreadable one are different answers, and that the bytes come back undecoded.
// Those belong beside the containment rule (paths.go), not beside the JSON
// decoder.
//
// # The wire shape is still the adapter's
//
// ReadFile takes an already-resolved path and an ExecFunc, and returns bytes or a
// typed local error. It does not decode a body, choose a status, or render a
// response.
//
// # Who issues the execs
//
// ReadFile builds the commands and hands them to ExecFunc; it does not run them.

// ReadFile returns the bytes of one guest file.
//
// Two commands, deliberately, and neither is cat alone:
//
//  1. `test -f <path>` distinguishes "not a readable file" (exit 1 for a missing
//     path, 2 for an unreadable one) from cat's OWN nonzero exits, which can mean a
//     broken fd or an I/O error rather than ENOENT. The SDK's 404 is specifically
//     "the file is not there", and answering 404 for a file that exists but could
//     not be read would tell the client something false.
//  2. `cat` emits the bytes. Its stdout is ExecResult.Stdout, a []byte, and the
//     path is passed as an ARGV element rather than spliced into a shell command,
//     so a file containing \x00, \xff or \xfe survives the round trip: nothing here
//     decodes the bytes. cat was chosen over a second port method (there is none
//     available) and over base64 (which would add an encode/decode step that must
//     itself be proven lossless).
//
// A missing file is ErrNotFound; a file that exists but could not be inspected, or
// that cat failed to read, is a *GuestFailure. The distinction is the whole reason
// the probe exists.
func ReadFile(exec ExecFunc, file string) ([]byte, error) {
	if exec == nil {
		return nil, ErrNoExec
	}
	probe, err := exec(Command{Path: "test", Args: []string{"-f", file}})
	if err != nil {
		return nil, err
	}
	if probe.ExitCode != 0 {
		if probe.ExitCode == 1 {
			// The SDK returns null for a 404, so this is the DESIGNED path for a
			// missing file.
			return nil, fmt.Errorf("%w: %q", ErrNotFound, file)
		}
		return nil, &GuestFailure{
			Op:       "inspect " + ShellQuote(file),
			ExitCode: probe.ExitCode,
			Message:  GuestFailureText(probe),
		}
	}

	res, err := exec(Command{Path: "cat", Args: []string{"--", file}})
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, &GuestFailure{
			Op:       "read " + ShellQuote(file),
			ExitCode: res.ExitCode,
			Message:  GuestFailureText(res),
		}
	}
	// An empty file is a legal empty answer; the caller renders it as a 200 with no
	// body, which the SDK takes as the same thing.
	return res.Stdout, nil
}
