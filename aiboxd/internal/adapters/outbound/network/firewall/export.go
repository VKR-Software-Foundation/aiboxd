package firewall

import (
	"context"

	"aiboxd/internal/adapters/outbound/network/ports"
)

// This file exposes the confirmation STATE to the black-box tests. The state is
// unexported because it is an implementation detail of the delete loops, but its
// values have to be distinguishable from outside the package or the tests cannot
// show that "nobody read the host" is not "a rule is there".
//
// The names say what a value MEANS, never what it numbers, so no assertion can
// pass by re-stating iota's order; that order is pinned by mutation instead. No
// overrideable variable lives here: a value a build can flip is a value a build
// can ship flipped.

// The three states, under names a caller outside this package can read.
const (
	// AbsentConfirmed is absentConfirmed: the host was re-read and the wanted
	// rule is not there.
	AbsentConfirmed = int(absentConfirmed)
	// StillPresentConfirmed is stillPresentConfirmed: the host was re-read and a
	// wanted rule IS there.
	StillPresentConfirmed = int(stillPresentConfirmed)
	// UnknownConfirmed is unknownConfirmed: the state was never established, and
	// it is returned only alongside a non-nil error.
	UnknownConfirmed = int(unknownConfirmed)
)

// ConfirmIptablesAbsentForTest runs the production confirmation, so a test can
// assert the state it returns rather than inferring it from a loop's verdict.
func ConfirmIptablesAbsentForTest(run ports.RunFunc, check []string) (int, error) {
	state, err := confirmIptablesAbsent(context.Background(), run, check)
	return int(state), err
}
