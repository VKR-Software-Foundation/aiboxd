package verbs

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"fmt"

	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/deps"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/invoke"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/render"
	"aiboxd/internal/domain/sandbox"
)

// This file is the `sandbox create` verb: build the use case's command from the
// parsed flags and the settings the configuration chain resolved, run it, store
// the aggregate and print it.
//
// It is separate from sandbox.go so the group's dispatch, flag parsing and table
// rendering are not interleaved with the four verb bodies: a reader asking "what
// does create do" should not have to step over list's table.

// RunCreate creates one sandbox, stores it and prints it.
func RunCreate(ctx context.Context, inv *invoke.Invocation) (int, error) {
	cmd, err := sandboxCreateCommand(inv.Options, inv.Flags)
	if err != nil {
		return options.ExitFail, err
	}
	code, _, err := RunCreateWith(ctx, inv, cmd)
	return code, err
}

// RunCreateWith is create's body for an ALREADY-BUILT command.
//
// It is the seam `run` uses: the daemon has resolved its own image, memory, vCPUs,
// gid policy and resolvers, and rebuilding them from a flag set would drop every
// one of those. Both callers store, print and report identically because both call
// this, and both get the aggregate back rather than looking it up again.
//
// THE AGGREGATE IS RETURNED. The demo needs it for its boot report, and fetching it
// back through repo.IDs()[0] would select whichever sandbox the map iterated to
// first once a second one exists.
func RunCreateWith(_ context.Context, inv *invoke.Invocation, cmd sandbox.CreateCommand) (int, *sandbox.Sandbox, error) {
	sb, err := deps.CreateHook(inv.Deps, cmd)
	if err != nil {
		return options.ExitFail, nil, err
	}
	// The aggregate is STORED because every other verb reaches a sandbox through
	// the repo; a create that only printed would make `list` empty afterwards.
	inv.Repo.Put(sb)

	if inv.JSON {
		if err := render.WriteJSON(inv.Stdout, render.RecordOf(sb)); err != nil {
			return options.ExitFail, sb, err
		}
		return options.ExitOK, sb, nil
	}
	// STDOUT CARRIES ONLY WHAT A SCRIPT CONSUMES: the id, exactly as `list -q` and
	// `get -q` print it, so one capture works for all three. The sentence that says
	// what was created is human confirmation and goes to stderr.
	if _, err := fmt.Fprintln(inv.Stdout, sb.ID()); err != nil {
		return options.ExitFail, sb, err
	}
	r := render.RecordOf(sb)
	fmt.Fprintf(inv.Stderr, "created %s (%s, %s)\n", r.ID, r.Image, r.State)
	return options.ExitOK, sb, nil
}

// sandboxCreateCommand builds the use case's command from the parsed flags and
// the operator settings the chain resolved.
//
// The two settings that are not create's own flags are read from the RESOLVED
// options, and resolved HERE from the values the chain left: -gid-policy and -dns
// are group settings, and a create that ignored them would launch a guest whose
// uid policy and resolvers differ from what the operator wrote. deps.Open
// resolves the same two settings for backend construction, but sandbox.Deps has
// no fields for them, so the command re-derives them from the parsed options;
// that also keeps the command correct in a test that supplies its own Deps.
func sandboxCreateCommand(opts *options.Options, c *options.SandboxCreateOptions) (sandbox.CreateCommand, error) {
	policy, err := opts.ResolveGIDPolicy()
	if err != nil {
		return sandbox.CreateCommand{}, err
	}
	dns, err := opts.DNSServerList(deps.ResolvConfPath(), deps.ResolvFallbackPath())
	if err != nil {
		return sandbox.CreateCommand{}, err
	}
	return sandbox.CreateCommand{
		Image:     c.Image,
		MemoryMiB: c.Memory,
		VCPUs:     c.VCPUs,
		GIDPolicy: policy,
		DNS:       dns,
	}, nil
}
