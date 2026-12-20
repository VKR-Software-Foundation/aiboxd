package fs

import (
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/client"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/help"
	"aiboxd/internal/adapters/inbound/cli/daemonverbs/verbs"
	"aiboxd/internal/adapters/inbound/cli/options"
	"context"
	"errors"
	"fmt"
	"io"
)

// --- mkdir --------------------------------------------------------------------

// fsMkdirBody is `aiboxd fs mkdir NAME PATH`: create PATH and any missing
// parents in the sandbox. A second call on an existing directory succeeds, which
// is the route's own promise rather than something this side adds.
func fsMkdirBody(args []string, stdout, stderr io.Writer) int {
	inv, err := client.NewInvocation("fs mkdir", args)
	if err != nil {
		return verbs.Fail(stderr, err)
	}
	if inv.Flags.Help {
		fmt.Fprint(stdout, help.VerbUsage("fs mkdir"))
		return options.ExitOK
	}
	if len(inv.Args) != 2 {
		return options.ExitFor(stderr, options.UsageErr(errors.New("aiboxd fs mkdir NAME PATH")))
	}
	name, guestPath := inv.Args[0], inv.Args[1]

	cleanPath, cleanCwd, err := fsTarget(guestPath, inv.Flags.Cwd)
	if err != nil {
		return options.ExitFor(stderr, options.UsageErr(err))
	}

	sessionID, err := client.CurrentSession(context.Background(), inv, name)
	if err != nil {
		return verbs.Fail(stderr, err)
	}
	if err := inv.Client.Mkdir(context.Background(), sessionID, cleanPath, cleanCwd); err != nil {
		return verbs.Fail(stderr, client.WithCredentialHint(err, inv.TokenPath))
	}
	fmt.Fprintf(stderr, "created %s in %s\n", guestPath, name)
	return options.ExitOK
}
