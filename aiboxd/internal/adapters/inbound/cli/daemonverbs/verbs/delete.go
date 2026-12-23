package verbs

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/client"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/options"
	wireclient "aiboxd/internal/adapters/outbound/client"
	"context"
	"errors"
	"fmt"
	"io"
)

// --- delete -------------------------------------------------------------------

// DeleteCmd is `aiboxd delete NAME`: remove a sandbox record from the running
// daemon.
//
// A RUNNING sandbox is refused locally before any DELETE is sent; -force
// permits the delete in one step by stopping the sandbox as part of it (the
// server's force=true opt-in enforces the same gate). The deleted record is
// printed under -json; the human confirmation goes to stderr and stdout stays
// empty.
func DeleteCmd(args []string, stdout, stderr io.Writer) int {
	return DeleteCmdAs("delete", args, stdout, stderr)
}

// DeleteCmdAs is DeleteCmd under the verb key verb.
func DeleteCmdAs(verb string, args []string, stdout, stderr io.Writer) int {
	inv, err := client.NewInvocation(verb, args)
	if err != nil {
		return Fail(stderr, err)
	}
	if inv.Flags.Help {
		fmt.Fprint(stdout, help.VerbUsage(verb))
		return options.ExitOK
	}
	if len(inv.Args) != 1 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd "+verb+" NAME")))
	}
	name := inv.Args[0]

	sb, err := inv.Client.Get(context.Background(), name)
	if err != nil {
		return Fail(stderr, client.WithCredentialHint(err, inv.TokenPath))
	}
	if sb.Status == wireclient.StatusRunning && !inv.Flags.Force {
		return Fail(stderr, fmt.Errorf("sandbox %q is running; stop it first or pass -force", name))
	}
	deleted, err := inv.Client.Delete(context.Background(), name, inv.Flags.OrphanSnapshots, inv.Flags.Force)
	if err != nil {
		return Fail(stderr, client.WithCredentialHint(err, inv.TokenPath))
	}
	if inv.Flags.JSON {
		if err := options.WriteJSON(stdout, deleted); err != nil {
			return Fail(stderr, err)
		}
		return options.ExitOK
	}
	fmt.Fprintf(stderr, "deleted %s: session=%s status=%s\n", name,
		deleted.CurrentSessionID, deleted.Status)
	return options.ExitOK
}
