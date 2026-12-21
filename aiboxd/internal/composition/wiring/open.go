package wiring

import (
	"errors"
	"fmt"

	"aiboxd/internal/adapters/outbound/fake"
)

// ErrRealBackendUnavailable is the sentinel for "this binary was asked for the
// real adapters and could not wire them".
var ErrRealBackendUnavailable = errors.New("real backend unavailable")

// Open constructs the adapters for backendName.
//
// The fake path needs no root, no Firecracker and no network; it is the default
// because that is what `make conformance` and the sandbox verbs run against. The
// real path constructs the host adapters and the guest agent, and reports every
// failure as ErrRealBackendUnavailable.
func Open(backendName string, c RealConfig) (Adapters, error) {
	if backendName != BackendReal {
		rec := fake.NewRecorder()
		return Adapters{
			Runtime:   fake.NewRuntime(rec),
			Network:   fake.NewNetwork(rec),
			Store:     fake.NewArtifactStore(rec),
			Agent:     fake.NewAgent(rec),
			Snapshots: fake.NewSnapshotStore(rec),
			IDs:       fake.NewIDs(),
		}, nil
	}

	a, err := RealAdapters(c)
	if err != nil {
		return Adapters{}, fmt.Errorf("%w: %w", ErrRealBackendUnavailable, err)
	}
	return a, nil
}
