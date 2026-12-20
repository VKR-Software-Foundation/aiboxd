package options

import (
	"fmt"

	"aiboxd/internal/contexts/sandbox"
)

// Validate rejects a -memory or -vcpus value the operator typed but the command
// cannot honour.
//
// -memory and -vcpus are checked for POSITIVITY here rather than left to the
// domain, because the domain reads 0 as "use the default": `create -memory=0`
// then silently became a 256 MiB guest. A number that was typed is either used
// or refused.
func (c *SandboxCreateOptions) Validate() error {
	if c.Memory <= 0 {
		return UsageErr(fmt.Errorf("-memory=%d: guest memory must be a positive number of MiB "+
			"(the minimum is %d)", c.Memory, sandbox.MinMemoryMiB))
	}
	if c.VCPUs <= 0 {
		return UsageErr(fmt.Errorf("-vcpus=%d: the guest must have at least one vCPU", c.VCPUs))
	}
	return nil
}
