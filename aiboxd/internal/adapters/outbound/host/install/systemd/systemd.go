package systemd

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"aiboxd/internal/adapters/outbound/host/install/options"
)

// systemdRunError carries systemctl's stderr so the caller can classify an
// absent unit or a host without systemd running instead of treating both as a
// fatal activation failure.
type systemdRunError struct {
	args   []string
	stderr string
	err    error
}

func (e *systemdRunError) Error() string {
	if msg := strings.TrimSpace(e.stderr); msg != "" {
		return fmt.Sprintf("systemctl %s: %s (%v)", strings.Join(e.args, " "), msg, e.err)
	}
	return fmt.Sprintf("systemctl %s: %v", strings.Join(e.args, " "), e.err)
}

func (e *systemdRunError) Unwrap() error      { return e.err }
func (e *systemdRunError) StderrText() string { return e.stderr }

// defaultSystemd runs systemctl directly, with no shell, capturing stderr so
// the caller can tell "not running" and "unit absent" apart from real failures.
// A missing systemctl returns exec.ErrNotFound so the caller can warn and skip.
func defaultSystemd(args ...string) error {
	path, err := exec.LookPath("systemctl")
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return exec.ErrNotFound
		}
		return err
	}
	cmd := exec.Command(path, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return &systemdRunError{args: args, stderr: stderr.String(), err: err}
	}
	return nil
}

// systemdRunner resolves the systemd dependency, defaulting to the real
// systemctl.
func systemdRunner(o *options.Opts) func(args ...string) error {
	if o.Systemd != nil {
		return o.Systemd
	}
	return defaultSystemd
}

type systemdOutcome int

const (
	systemdFatal systemdOutcome = iota
	systemdSkipSequence
	systemdContinue
)

// classifySystemdError separates a host where systemd is not running (skip the
// remaining steps), an absent or unloaded unit (warn and continue), and every
// other failure (fatal).
func classifySystemdError(err error) (systemdOutcome, string) {
	if errors.Is(err, exec.ErrNotFound) {
		return systemdSkipSequence, "systemctl not found"
	}
	var se interface{ StderrText() string }
	if !errors.As(err, &se) {
		return systemdFatal, ""
	}
	low := strings.ToLower(se.StderrText())
	switch {
	case strings.Contains(low, "has not been booted with systemd"),
		strings.Contains(low, "systemd as init system"),
		strings.Contains(low, "failed to connect to bus"),
		strings.Contains(low, "can't operate"):
		return systemdSkipSequence, "systemd is not running"
	case strings.Contains(low, "not loaded"),
		strings.Contains(low, "does not exist"),
		strings.Contains(low, "not found"):
		return systemdContinue, "unit is not loaded"
	}
	return systemdFatal, ""
}

// runSystemdSteps runs one systemctl sequence. An absent or non-running
// systemd warns and skips the rest; an absent/unloaded unit warns and continues;
// any other failure returns ExitFail.
func runSystemdSteps(opts *options.Opts, command string, steps [][]string, stderr io.Writer) int {
	run := systemdRunner(opts)
	for _, args := range steps {
		if err := run(args...); err != nil {
			outcome, reason := classifySystemdError(err)
			joined := strings.Join(args, " ")
			switch outcome {
			case systemdSkipSequence:
				fmt.Fprintf(stderr, "%s: warning: %s; skipped %s\n", command, reason, joined)
				return options.ExitOK
			case systemdContinue:
				fmt.Fprintf(stderr, "%s: warning: %s (%v); continuing\n", command, reason, err)
				continue
			default:
				fmt.Fprintf(stderr, "%s: systemctl %s: %v\n", command, joined, err)
				return options.ExitFail
			}
		}
	}
	return options.ExitOK
}

// activateUnit enables the installed unit path, reloads systemd and restarts
// the service. Live installs only: a staged install makes no systemctl calls.
func ActivateUnit(opts *options.Opts, unitPath string, stderr io.Writer) int {
	return runSystemdSteps(opts, "aiboxd install", [][]string{
		{"enable", unitPath},
		{"daemon-reload"},
		{"restart", "aiboxd.service"},
	}, stderr)
}

// deactivateUnit stops and disables the service before its files are removed.
func DeactivateUnit(opts *options.Opts, stderr io.Writer) int {
	return runSystemdSteps(opts, "aiboxd uninstall", [][]string{
		{"stop", "aiboxd.service"},
		{"disable", "aiboxd.service"},
	}, stderr)
}

// reloadUnit reloads systemd after the files were removed or purged.
func ReloadUnit(opts *options.Opts, stderr io.Writer) int {
	return runSystemdSteps(opts, "aiboxd uninstall", [][]string{
		{"daemon-reload"},
	}, stderr)
}

// SignalReload sends the running daemon a SIGHUP, which is what makes it re-read
// its config and apply the reloadable keys (daemonrun/reload.go). It is the
// counterpart of the unit's `ExecReload=/bin/kill -HUP $MAINPID`.
//
// It is NOT ReloadUnit: `systemctl daemon-reload` only re-reads unit files and
// never reaches the process, so using it for `config set -reload` would report a
// reload that never happened. The classification is shared because the failure
// modes are the same ones: no systemd (warn and skip), no unit (warn and
// continue), anything else fatal.
func SignalReload(opts *options.Opts, stderr io.Writer) int {
	return runSystemdSteps(opts, "aiboxd config set", [][]string{
		{"kill", "-HUP", "aiboxd.service"},
	}, stderr)
}
