// Package runner executes the external commands the artifact pipeline shells
// out to (mkfs.ext4, cp) and carries the failing command's stderr, which is the
// only way to tell "this filesystem cannot reflink" apart from any other cp
// failure.
package runner

import (
	"context"
	"os/exec"
	"strings"
)

// Runner runs an external command. It is a field rather than a direct
// exec.Command call so a test can assert the exact argv (that cp was asked for
// --reflink=always, demo/cmd/reflink/main.go:62) and drive the failure path
// without depending on the host filesystem's reflink support.
type Runner func(ctx context.Context, name string, args ...string) error

// Exec is the production Runner.
func Exec(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	// stderr is captured so a failure can name the cause (see disk's
	// isReflinkUnsupported) instead of returning a bare exit status.
	var stderr cappedBuffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		return &CommandError{Name: name, Args: args, Stderr: stderr.String(), Err: err}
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

// CommandError carries the failing command's stderr.
type CommandError struct {
	Name   string
	Args   []string
	Stderr string
	Err    error
}

// StderrText is the captured stderr, for a caller that classifies the failure
// (the pack retry reads it for ENOSPC markers, the cloner for reflink errors).
func (e *CommandError) StderrText() string { return e.Stderr }

func (e *CommandError) Error() string {
	args := strings.Join(e.Args, " ")
	if e.Stderr != "" {
		return e.Name + " " + args + ": " + e.Err.Error() + ": " + strings.TrimSpace(e.Stderr)
	}
	return e.Name + " " + args + ": " + e.Err.Error()
}

func (e *CommandError) Unwrap() error { return e.Err }
