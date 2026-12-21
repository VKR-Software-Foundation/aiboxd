package support

import (
	"context"

	"aiboxd/internal/adapters/outbound/fake"
	"aiboxd/internal/domain/sandbox"
)

// BlockingRuntime wraps a *fake.Runtime and calls BeforeBoot inside Boot. A test parks
// a create inside the boot to observe what is or is not serialized against it for
// the boot's whole duration.
//
// Only the hook is added here; every other method is the wrapped Runtime's own.
type BlockingRuntime struct {
	*fake.Runtime
	// BeforeBoot, when set, runs inside Boot before it returns. A test blocks
	// here to hold the boot open.
	BeforeBoot func(spec sandbox.BootSpec)
}

// Boot records the boot and then parks in BeforeBoot, if one is installed.
func (r *BlockingRuntime) Boot(ctx context.Context, spec sandbox.BootSpec) (sandbox.Machine, error) {
	m, err := r.Runtime.Boot(ctx, spec)
	if r.BeforeBoot != nil {
		r.BeforeBoot(spec)
	}
	return m, err
}

// compile-time proof that the wrapper still satisfies the port it fakes.
var _ sandbox.Runtime = (*BlockingRuntime)(nil)
