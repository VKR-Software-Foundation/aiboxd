package model

import (
	"fmt"

	"aiboxd/internal/contexts/sandbox"
)

// SandboxCreateOptions is what `create`'s own flags parse into.
type SandboxCreateOptions struct {
	Image  string
	Memory int
	VCPUs  int
	Quiet  bool
}

// Validate rejects a -memory or -vcpus value the operator typed but the command cannot honour.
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
