package fake

import (
	"context"

	"aiboxd/internal/ports"
)

// BlockingRuntime wraps a *Runtime and calls BeforeBoot inside Boot. A test parks
// a create inside the boot to observe what is or is not serialized against it for
// the boot's whole duration.
//
// Only the hook is added here; every other method is the wrapped Runtime's own.
type BlockingRuntime struct {
	*Runtime
	// BeforeBoot, when set, runs inside Boot before it returns. A test blocks
	// here to hold the boot open.
	BeforeBoot func(spec ports.BootSpec)
}

// Boot records the boot and then parks in BeforeBoot, if one is installed.
func (r *BlockingRuntime) Boot(ctx context.Context, spec ports.BootSpec) (ports.Machine, error) {
	m, err := r.Runtime.Boot(ctx, spec)
	if r.BeforeBoot != nil {
		r.BeforeBoot(spec)
	}
	return m, err
}

// compile-time proof that the wrapper still satisfies the port it fakes.
var _ ports.Runtime = (*BlockingRuntime)(nil)
