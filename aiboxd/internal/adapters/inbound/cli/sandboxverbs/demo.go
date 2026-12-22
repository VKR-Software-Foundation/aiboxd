package sandboxverbs

import (
	"context"
	"errors"
	"io"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/invoke"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/verbs"
	"aiboxd/internal/domain/sandbox"
)

// This file is the DEMO SEAM `aiboxd run` uses when it has no -http.
//
// `run` prints create, exec, stop, stop again — the same four verbs a person
// would type. It used to carry its own inline copy of the create/exec/stop block,
// so the invariants the demo demonstrates (a second stop is idempotent, an exec
// after stop is a typed refusal) were proved by a path only the demo took. These
// two functions let the daemon reach the SAME verb bodies the group dispatches
// without a verb package importing another verb, and without the daemon
// reconstructing an invocation the group owns.

// DemoWiring is invoke.DemoWiring re-exported for callers whose import
// allow-list names only the slice root.
type DemoWiring = invoke.DemoWiring

// DemoCreate runs the `create` verb body against deps and a pre-built command,
// with stdout and stderr discarded.
//
// THE AGGREGATE IS RETURNED. The demo needs it for its boot report, and fetching
// it back through repo.IDs()[0] would select whichever sandbox the map iterated
// to first once a second one exists.
func DemoCreate(ctx context.Context, opts *options.Options, deps sandbox.Deps, repo *sandbox.Repo,
	cmd sandbox.CreateCommand) (int, *sandbox.Sandbox, error) {
	depsCopy := deps
	inv := &invoke.Invocation{
		Options: opts,
		Deps:    &depsCopy,
		Repo:    repo,
		Stdout:  io.Discard,
		Stderr:  io.Discard,
	}
	return verbs.RunCreateWith(ctx, inv, cmd)
}

// DemoExec runs the `exec` verb body for sandboxID with argv, streaming to stdout
// and stderr.
//
// It is exec's own body rather than a second implementation: the guest's streams
// go to the caller's and the exit code is the guest's, exactly as a typed
// `sandbox exec` behaves.
func DemoExec(ctx context.Context, opts *options.Options, deps sandbox.Deps, repo *sandbox.Repo,
	w *invoke.DemoWiring, sandboxID string, argv []string, stdout, stderr io.Writer) (int, error) {
	if w == nil || w.CmdDeps == nil {
		return options.ExitFail, errors.New("aiboxd sandbox-dev exec has no command wiring bound")
	}
	depsCopy := deps
	inv := &invoke.Invocation{
		Options: opts,
		Deps:    &depsCopy,
		Repo:    repo,
		Args:    append([]string{sandboxID}, argv...),
		Stdout:  stdout,
		Stderr:  stderr,
		Painter: PainterForStdout(stdout),
	}
	inv.CmdDeps = w.CmdDeps
	return verbs.RunExec(ctx, inv)
}

// DemoStop runs the `stop` verb body for sandboxID, writing its confirmation to
// stderr and leaving stdout untouched (unless JSON is set, which DemoStop never does).
//
// The demo silences its SECOND stop by passing io.Discard for both writers: the
// first proves the transition, the second proves idempotence, and both go
// through the verb.
func DemoStop(ctx context.Context, opts *options.Options, deps sandbox.Deps, repo *sandbox.Repo,
	w *invoke.DemoWiring, sandboxID string, stdout, stderr io.Writer) (int, error) {
	if w == nil || w.Stop == nil {
		return options.ExitFail, errors.New("aiboxd sandbox-dev stop has no use case bound")
	}
	depsCopy := deps
	inv := &invoke.Invocation{
		Options: opts,
		Deps:    &depsCopy,
		Repo:    repo,
		Args:    []string{sandboxID},
		Stdout:  stdout,
		Stderr:  stderr,
		Painter: PainterForStdout(stdout),
	}
	inv.Stop = w.Stop
	return verbs.RunStop(ctx, inv)
}
