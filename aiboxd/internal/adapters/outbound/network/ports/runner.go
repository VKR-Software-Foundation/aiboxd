// Package ports holds the network adapter's outward-facing seams: the command
// runner, the firewall tool, the argv-shaped run function they share, and the
// error values a caller of this slice branches on.
//
// It imports the standard library only. Nothing here knows about netns, naming
// or egress, which is what lets firewall, egress and the root package above it
// share one runner shape without importing each other.
package ports

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// Runner executes one external command and returns its stdout.
//
// It is the slice's only process seam. Nothing in the slice reaches for os/exec
// directly except ExecRunner, so the whole sequence is testable without root,
// without /dev/net/tun and without creating a single namespace.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (stdout []byte, err error)
}

// ExecRunner is the production Runner: exec.CommandContext, with stderr
// captured so a failure can name what the command said.
type ExecRunner struct{}

// Run executes name args... and returns stdout. A non-zero exit is a
// *CmdError carrying the command, the exit code and stderr.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return out, &CmdError{Cmd: append([]string{name}, args...), Code: code, Stderr: stderr.String(), Err: err}
	}
	return out, nil
}

// CmdError is a failed command: the argv that ran, its exit code, its stderr
// and the underlying error. It exists so a caller can tell a netns failure from
// a TAP failure by what the command said, not by a bare "failed".
type CmdError struct {
	Cmd    []string
	Code   int
	Stderr string
	Err    error
}

// Command returns the argv as one line, in the shape it was invoked.
func (e *CmdError) Command() string { return strings.Join(e.Cmd, " ") }

// Error names the command, its exit code and its stderr.
func (e *CmdError) Error() string {
	msg := fmt.Sprintf("command %q exited %d", e.Command(), e.Code)
	if s := strings.TrimSpace(e.Stderr); s != "" {
		msg += ": " + s
	}
	return msg
}

// Unwrap exposes the underlying error so errors.Is and errors.As see through
// the wrap.
func (e *CmdError) Unwrap() error { return e.Err }

// RunFunc is the argv-shaped form of Runner, used by the firewall tools so they
// do not depend on any runner type. It matches the root adapter's run method,
// so a method value can be passed directly.
type RunFunc = func(ctx context.Context, argv []string) ([]byte, error)

// Run executes one argv through a Runner, naming the command on failure.
//
// A runner may return a bare error (a test recorder does); it is wrapped in a
// *CmdError so the command is always named.
func Run(r Runner, ctx context.Context, argv []string) ([]byte, error) {
	if len(argv) == 0 {
		return nil, &CmdError{Cmd: argv, Code: -1, Err: errors.New("empty argv"), Stderr: "empty argv"}
	}
	out, err := r.Run(ctx, argv[0], argv[1:]...)
	if err != nil {
		var ce *CmdError
		if !errors.As(err, &ce) {
			return out, &CmdError{Cmd: argv, Code: -1, Err: err, Stderr: err.Error()}
		}
		return out, err
	}
	return out, nil
}

var (
	// ErrInvalidConfig is returned for a configuration that could not work.
	ErrInvalidConfig = errors.New("network: invalid configuration")
	// ErrNetNSCreate is the netns creation failure. It is separate from the
	// carrier failure because the causes and the fixes are unrelated: this one
	// is a permission or module problem, the other is a VMM that never
	// attached.
	ErrNetNSCreate = errors.New("network: create network namespace")
	// ErrCarrierTimeout is returned when the TAP never reports LOWER_UP.
	//
	// LOWER_UP, not UP: a TAP we set up ourselves reports UP from that moment,
	// and "LOWER_UP" contains "UP", so a check for UP both proves nothing and
	// cannot fail (run.sh's LOWER_UP note). LOWER_UP is set only while a process holds
	// the tun fd (run.sh's LOWER_UP note), which is exactly "the VMM opened the NIC".
	ErrCarrierTimeout = errors.New("network: TAP carrier never came up")
	// ErrNoFirewallTool is returned by Egress when the host has neither
	// iptables nor nft, and also when `firewall-backend` names one of the two
	// and THAT binary is not installed here: detection never overrides an
	// operator's explicit choice, so the mismatch is reported rather than
	// silently served by the other frontend.
	//
	// It is a named error rather than a skipped step because a sandbox with no
	// NAT has no egress while looking perfectly healthy from the outside: the
	// guest boots, the agent answers, every command runs, and only traffic
	// that leaves the /30 fails. Naming the tool is what makes the fix
	// obvious.
	ErrNoFirewallTool = errors.New("network: no firewall tool for NAT")
	// ErrEgress is the wrapper for a failed egress step other than the missing
	// tool, so a caller can tell "the host cannot NAT" from "the netns is
	// wrong".
	ErrEgress = errors.New("network: wire sandbox egress")
	// ErrSubnetCollision is returned by Egress when the /30 derived for this
	// sandbox is already routed on ANOTHER device, i.e. another live sandbox
	// hashed to the same slot.
	//
	// It WRAPS ErrEgress: a caller that only knows the generic "the host cannot
	// wire this sandbox's egress" value must still see this as one of those
	// failures, and only a more specific caller should branch on the collision
	// itself. A sibling value would make errors.Is(err, ErrEgress) false and the
	// two failures indistinguishable to the coarser caller.
	//
	// It is a typed error rather than a warning because sharing the subnet IS
	// the original defect: the host route is keyed by address prefix, so two
	// sandboxes on one /30 cannot both receive replies, and neither one fails
	// loudly. Refusing the second sandbox is the only outcome that cannot be
	// silently wrong — and because NetworkIDs are control-plane-chosen, the
	// operator's fix (re-id the sandbox) is available.
	ErrSubnetCollision = fmt.Errorf("%w: sandbox subnet already in use", ErrEgress)
)
