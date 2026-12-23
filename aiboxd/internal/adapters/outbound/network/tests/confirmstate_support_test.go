package tests

import (
	"aiboxd/internal/adapters/outbound/network/firewall"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"context"
)

// This file is the slice's only seam into the firewall package's confirmation
// STATE. The state is unexported there because it is an implementation detail of
// the delete loops, but its values have to be distinguishable from outside or the
// tests cannot show that "nobody read the host" is not "a rule is there".
//
// The names are spelled for what a value MEANS, never for its number, so an
// assertion cannot pass by re-stating iota's order.

// confirmStateForTest re-runs the presence probe through the production
// confirmation and returns the state it reports.
func confirmStateForTest(rec *testkit.Runner, check []string) (int, error) {
	run := func(c context.Context, argv []string) ([]byte, error) {
		return rec.Run(c, argv[0], argv[1:]...)
	}
	return firewall.ConfirmIptablesAbsentForTest(run, check)
}

// The three states, under names a test can read.
const (
	TestAbsentConfirmed       = firewall.AbsentConfirmed
	TestStillPresentConfirmed = firewall.StillPresentConfirmed
	TestUnknownConfirmed      = firewall.UnknownConfirmed
)
