package artifacts

import (
	"context"
	"errors"
	"os/exec"
	"strings"
)

// runner runs an external command. It is a field rather than a direct
// exec.Command call so a test can assert the exact argv (that cp was asked for
// --reflink=always, demo/cmd/reflink/main.go:62) and drive the failure path
// without depending on the host filesystem's reflink support.
type runner func(ctx context.Context, name string, args ...string) error

// execRunner is the production runner.
func execRunner(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	// stderr is captured so a failure can name the cause (see isReflinkFailure)
	// instead of returning a bare exit status.
	var stderr cappedBuffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		return &commandError{name: name, args: args, stderr: stderr.String(), err: err}
	}
	return nil
}

// cappedBuffer collects a command's stderr up to limit bytes. A tool that
// writes a very long diagnostic should not be able to grow our memory without
// bound, while the first lines are what identify the failure.
type cappedBuffer struct {
	buf []byte
}

const stderrLimit = 64 << 10

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := stderrLimit - len(b.buf); room > 0 {
		if len(p) > room {
			b.buf = append(b.buf, p[:room]...)
		} else {
			b.buf = append(b.buf, p...)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string { return string(b.buf) }

// commandError carries the failing command's stderr, which is the only way to
// tell "this filesystem cannot reflink" apart from any other cp failure.
type commandError struct {
	name   string
	args   []string
	stderr string
	err    error
}

func (e *commandError) Error() string {
	args := strings.Join(e.args, " ")
	if e.stderr != "" {
		return e.name + " " + args + ": " + e.err.Error() + ": " + strings.TrimSpace(e.stderr)
	}
	return e.name + " " + args + ": " + e.err.Error()
}

func (e *commandError) Unwrap() error { return e.err }

// ErrReflinkUnsupported is returned when the destination filesystem cannot
// reflink. It is a NAMED error on purpose: cloning must fail loudly rather than
// silently falling back to a full copy of a 64 MiB artifact per sandbox
// (demo/cmd/reflink/main.go:62-65 treats a cp failure as fatal for the same
// reason).
var ErrReflinkUnsupported = errors.New("artifact filesystem does not support reflink")
