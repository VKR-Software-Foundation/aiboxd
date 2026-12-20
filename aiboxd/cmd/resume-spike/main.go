// Command resume-spike is the standalone gate that proves a stopped sandbox's
// preserved writable disk survives a fresh-VM resume.
//
// The flow, its ordering and its assertions live in aiboxd/internal/tools/resumespike so they
// can be tested without root; this file is only the process entry point. See that
// package's doc for what the spike proves and what only a real run can.
//
// -backend=fake (the default) proves the flow on any host. -backend=real needs
// root, KVM and the VM assets; `make resume-spike` builds this binary and does not
// run it, because it needs root and KVM.
package main

import (
	"context"
	"os"

	"aiboxd/internal/tools/resumespike"
)

func main() {
	os.Exit(resumespike.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}
