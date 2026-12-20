package verbs

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"errors"
	"fmt"

	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/invoke"
	"aiboxd/internal/adapters/inbound/cli/sandboxverbs/render"
)

// This file is the two READ verbs, `sandbox list` and `sandbox get`.
//
// They are together because they share one output contract: -json is the record
// array, -q is the ids one per line with nothing else, and the default is the
// cliui table. get is list with exactly one row, and splitting them would be
// splitting one contract across two files.

// RunList prints every sandbox this process holds.
//
// THREE OUTPUTS, one per switch, and the two machine ones are exact: -json is the
// record array, -q is the ids one per line with nothing else, and the default is the
// cliui table. An EMPTY repo is exit 0 with empty stdout in all three, and the
// sentence explaining why moves to stderr — human context, not data.
func RunList(_ context.Context, inv *invoke.Invocation) (int, error) {
	ids := inv.Repo.IDs()
	records := make([]render.Record, 0, len(ids))
	rows := make([][]string, 0, len(ids))
	for _, id := range ids {
		sb, err := inv.Repo.Get(id)
		if err != nil {
			return options.ExitFail, err
		}
		records = append(records, render.RecordOf(sb))
		rows = append(rows, render.Row(sb, inv.Painter))
	}

	if inv.JSON {
		if err := render.WriteJSON(inv.Stdout, records); err != nil {
			return options.ExitFail, err
		}
		return options.ExitOK, nil
	}
	if inv.Quiet {
		for _, id := range ids {
			if _, err := fmt.Fprintln(inv.Stdout, id); err != nil {
				return options.ExitFail, err
			}
		}
		if len(ids) == 0 {
			return options.ExitOK, emptyListNote(inv)
		}
		return options.ExitOK, nil
	}
	if len(rows) == 0 {
		return options.ExitOK, emptyListNote(inv)
	}
	fmt.Fprint(inv.Stdout, render.Table(rows, inv.Painter))
	return options.ExitOK, nil
}

// emptyListNote explains, on stderr, why an empty list is empty.
//
// The fact is about THIS process: sandbox.Repo is in-memory and nothing persists it, so
// an invocation cannot see a sandbox an earlier one created. The sentence says that
// and nothing about a lifetime it cannot observe.
func emptyListNote(inv *invoke.Invocation) error {
	_, err := fmt.Fprintln(inv.Stderr,
		"no sandboxes: this process holds none (a sandbox lives only in the process that created it)")
	return err
}

// RunGet prints one sandbox: the record under -json, the bare id under -q,
// and otherwise the same table `list` prints with its one row.
func RunGet(_ context.Context, inv *invoke.Invocation) (int, error) {
	if len(inv.Args) != 1 {
		return options.ExitUsage, options.UsageErr(errors.New("aiboxd sandbox get NAME"))
	}
	sb, err := inv.Repo.Get(inv.Args[0])
	if err != nil {
		return options.ExitFail, err
	}
	if inv.JSON {
		if err := render.WriteJSON(inv.Stdout, render.RecordOf(sb)); err != nil {
			return options.ExitFail, err
		}
		return options.ExitOK, nil
	}
	if inv.Quiet {
		_, err := fmt.Fprintln(inv.Stdout, sb.ID())
		return options.ExitOK, err
	}
	fmt.Fprint(inv.Stdout, render.Table([][]string{render.Row(sb, inv.Painter)}, inv.Painter))
	return options.ExitOK, nil
}
