package options

import "aiboxd/internal/infra/host/install"

// This file is the bridge between `run`'s two VMM no-file flags and the host
// policy that derives and cross-checks them.
//
// The RULE lives in internal/infra/host/install and is tested there against a table of
// host/ceiling/configured triples. The FLAGS live here, on the set registerFlags
// builds, and the names below are what the two call sites in cli.go and backend.go
// read.

// JailerNoFile is the jailer's descriptor budget: the operator's value if they
// gave one, else min(the host's hard limit, the configured ceiling).
func JailerNoFile(configured, ceiling, hostHard uint64) uint64 {
	return install.NoFile(configured, ceiling, hostHard)
}

// CheckJailerNoFile refuses a jailer limit above what the daemon itself may hold.
// Equal is legal.
func CheckJailerNoFile(jailer, hostHard uint64, jailerFlag, ceilingFlag string) error {
	return install.CheckNoFile(jailer, hostHard, jailerFlag, ceilingFlag)
}
