package sandboxverbs

import (
	"aiboxd/internal/delivery/cli/options"
	"context"
	"errors"
	"fmt"
)

// This file is the two READ verbs, `sandbox list` and `sandbox get`.
//
// They are together because they share one output contract: -json is the record
// array, -q is the ids one per line with nothing else, and the default is the
// cliui table. get is list with exactly one row, and splitting them would be
// splitting one contract across two files.

// runSandboxList prints every sandbox this process holds.
//
// THREE OUTPUTS, one per switch, and the two machine ones are exact: -json is the
// record array, -q is the ids one per line with nothing else, and the default is the
// cliui table. An EMPTY repo is exit 0 with empty stdout in all three, and the
// sentence explaining why moves to stderr — human context, not data.
func runSandboxList(_ context.Context, inv *sandboxInvocation) (int, error) {
	ids := inv.repo.IDs()
	records := make([]sandboxRecord, 0, len(ids))
	rows := make([][]string, 0, len(ids))
	for _, id := range ids {
		sb, err := inv.repo.Get(id)
		if err != nil {
			return options.ExitFail, err
		}
		records = append(records, recordOf(sb))
		rows = append(rows, sandboxRow(sb, inv.painter))
	}

	if inv.json {
		if err := writeJSON(inv.stdout, records); err != nil {
			return options.ExitFail, err
		}
		return options.ExitOK, nil
	}
	if inv.quiet {
		for _, id := range ids {
			if _, err := fmt.Fprintln(inv.stdout, id); err != nil {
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
	fmt.Fprint(inv.stdout, sandboxTable(rows, inv.painter))
	return options.ExitOK, nil
}

// emptyListNote explains, on stderr, why an empty list is empty.
//
// The fact is about THIS process: sandbox.Repo is in-memory and nothing persists it, so
// an invocation cannot see a sandbox an earlier one created. The sentence says that
// and nothing about a lifetime it cannot observe.
func emptyListNote(inv *sandboxInvocation) error {
	_, err := fmt.Fprintln(inv.stderr,
		"no sandboxes: this process holds none (a sandbox lives only in the process that created it)")
	return err
}

// runSandboxGet prints one sandbox: the record under -json, the bare id under -q,
// and otherwise the same table `list` prints with its one row.
func runSandboxGet(_ context.Context, inv *sandboxInvocation) (int, error) {
	if len(inv.args) != 1 {
		return options.ExitUsage, options.UsageErr(errors.New("aiboxd sandbox get NAME"))
	}
	sb, err := inv.repo.Get(inv.args[0])
	if err != nil {
		return options.ExitFail, err
	}
	if inv.json {
		if err := writeJSON(inv.stdout, recordOf(sb)); err != nil {
			return options.ExitFail, err
		}
		return options.ExitOK, nil
	}
	if inv.quiet {
		_, err := fmt.Fprintln(inv.stdout, sb.ID())
		return options.ExitOK, err
	}
	fmt.Fprint(inv.stdout, sandboxTable([][]string{sandboxRow(sb, inv.painter)}, inv.painter))
	return options.ExitOK, nil
}
