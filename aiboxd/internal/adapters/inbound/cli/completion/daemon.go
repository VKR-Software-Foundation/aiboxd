package completion

import (
	"context"
	"sort"
	"time"

	dclient "aiboxd/internal/adapters/inbound/cli/daemonverbs/client"
)

// daemonQueryTimeout bounds a lazy completion lookup so an unreachable daemon
// cannot stall the shell.
const daemonQueryTimeout = 300 * time.Millisecond

func querySandboxNames(connArgs []string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), daemonQueryTimeout)
	defer cancel()
	inv, err := dclient.NewInvocation("list", append([]string(nil), connArgs...))
	if err != nil || inv == nil || inv.Client == nil {
		return nil
	}
	sandboxes, err := inv.Client.List(ctx)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(sandboxes))
	for _, sb := range sandboxes {
		if sb.Name != "" {
			names = append(names, sb.Name)
		}
	}
	sort.Strings(names)
	return names
}
