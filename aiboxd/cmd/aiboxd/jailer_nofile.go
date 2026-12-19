package main

import "fmt"

// jailerNoFile is the rule the density design fixes, in one expression: the operator's
// value if they gave one, else min(the host's hard limit, the configured ceiling).
//
// # Why it is derived rather than defaulted
//
// The jailer sets the VMM's RLIMIT_NOFILE. A constant there is either too small for a
// busy guest or too large for the host that granted it, and "too large" is the
// failure that appears at the moment a VM is needed rather than at startup — the
// limit the CALLER cannot sustain is not a limit. Deriving from the host's hard limit
// means the number can be honoured, and the ceiling means a host with an enormous
// limit does not hand the VMM a figure that means nothing.
//
// A non-zero configured value is taken VERBATIM: an operator who states a number has
// made a decision, and the startup cross-check (checkJailerNoFile) is what refuses it
// when it is above what the daemon may hold.
func jailerNoFile(configured, ceiling, hostHard uint64) uint64 {
	if configured != 0 {
		return configured
	}
	if hostHard < ceiling {
		return hostHard
	}
	return ceiling
}

// checkJailerNoFile is the startup cross-check: the jailer may not be given more
// descriptors than the daemon itself may hold.
//
// A jailer above the daemon's hard limit is a configuration that would fail when the
// first guest starts, with an EMFILE inside the jail that names no flag. Refusing at
// startup names the number and both settings that produced it, which is the
// difference between a fixable message and a hunt.
//
// EQUAL is legal: the jailer and the daemon may hold the same number.
func checkJailerNoFile(jailer, hostHard uint64, jailerFlag, ceilingFlag string) error {
	if jailer > hostHard {
		return fmt.Errorf("%s resolves to %d descriptors, above this process's hard "+
			"RLIMIT_NOFILE of %d: the jailer cannot be granted more than the daemon may hold. "+
			"Lower %s (or %s if it is deriving), or raise the hard limit for the service "+
			"(LimitNOFILE=%d) and restart", jailerFlag, jailer, hostHard, jailerFlag, ceilingFlag, hostHard)
	}
	return nil
}
