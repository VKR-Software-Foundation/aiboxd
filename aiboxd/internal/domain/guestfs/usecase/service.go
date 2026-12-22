package usecase

import (
	"fmt"

	"aiboxd/internal/domain/guestfs/model"
	"aiboxd/internal/domain/guestfs/ports"
)

// Service owns the guest filesystem verbs: reading a file, creating a directory
// and planning a file write.
//
// The exec seam is a per-request argument, not a field: resolving a session to a
// machine and mapping a channel failure are the adapter's jobs. The service holds
// only what must survive between requests — the staging-name source.
type Service struct {
	staging ports.StagingNameSource
}

// NewService wires the service against deps.
//
// It panics when deps.Validate() fails. An invalid Deps is a programmer error at
// composition-root wiring time, not a runtime condition a caller can act on.
func NewService(deps ports.Deps) *Service {
	if err := deps.Validate(); err != nil {
		panic(err)
	}
	return &Service{staging: deps.Staging}
}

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
func (s *Service) ReadFile(exec ports.Exec, file string) ([]byte, error) {
	if exec == nil {
		return nil, model.ErrNoExec
	}
	probe, err := exec(model.Command{Path: "test", Args: []string{"-f", file}})
	if err != nil {
		return nil, err
	}
	if probe.ExitCode != 0 {
		if probe.ExitCode == 1 {
			// The SDK returns null for a 404, so this is the DESIGNED path for a
			// missing file.
			return nil, fmt.Errorf("%w: %q", model.ErrNotFound, file)
		}
		return nil, &model.GuestFailure{
			Op:       "inspect " + model.ShellQuote(file),
			ExitCode: probe.ExitCode,
			Message:  model.GuestFailureText(probe),
		}
	}

	res, err := exec(model.Command{Path: "cat", Args: []string{"--", file}})
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, &model.GuestFailure{
			Op:       "read " + model.ShellQuote(file),
			ExitCode: res.ExitCode,
			Message:  model.GuestFailureText(res),
		}
	}
	// An empty file is a legal empty answer; the caller renders it as a 200 with no
	// body, which the SDK takes as the same thing.
	return res.Stdout, nil
}

// Mkdir creates dir in the guest and reports the guest's refusal.
//
// A non-zero exit is a REFUSAL about a path that resolved and was inside the
// sandbox, so it is a GuestFailure rather than a transport error: the caller must
// be able to say "the guest would not create this" without claiming the daemon
// broke. A 409/410/422 would invite the SDK's withResume to retry it, which is why
// this is a typed 4xx and not a state code.
func (s *Service) Mkdir(exec ports.Exec, dir string) error {
	if exec == nil {
		return model.ErrNoExec
	}
	res, err := exec(model.MkdirCommands(dir)[0])
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return &model.GuestFailure{
			Op:       "mkdir -p " + model.ShellQuote(dir),
			ExitCode: res.ExitCode,
			Message:  model.GuestFailureText(res),
		}
	}
	return nil
}
