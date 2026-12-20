package adapters

import (
	"fmt"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/composition/wiring"
	"aiboxd/internal/shared/kernel"
	"aiboxd/internal/testkit/fake"
)

// This file is the ONE constructor for the chosen backend's adapters. It is the
// only place a concrete adapter is created, and the only place the daemon and the
// in-process sandbox group share a definition of "which adapters run".

// ErrRealBackendUnavailable reports that this host cannot construct the real
// adapters, so a caller can tell it from a wrong request.

// Open constructs the adapters for backendName.
//
// The fake path needs no root, no Firecracker and no network; it is the default
// because that is what `make conformance` and the sandbox verbs run against. The
// real path constructs the three host adapters and the guest agent, and reports
// every failure as ErrRealBackendUnavailable.
func Open(backendName string, opts *options.Options, policy kernel.UserGroupPolicy, dns []string, hostHard uint64) (wiring.Adapters, error) {
	if backendName != options.BackendReal {
		rec := fake.NewRecorder()
		return wiring.Adapters{
			Runtime:   fake.NewRuntime(rec),
			Network:   fake.NewNetwork(rec),
			Store:     fake.NewArtifactStore(rec),
			Agent:     fake.NewAgent(rec),
			Snapshots: fake.NewSnapshotStore(rec),
		}, nil
	}

	ids := opts.NewVMIDs()
	store, err := ArtifactsNew(options.ArtifactsConfig(opts, policy, dns))
	if err != nil {
		return wiring.Adapters{}, fmt.Errorf("%w: %w", options.ErrRealBackendUnavailable, err)
	}
	fc, err := firecrackerNew(opts.FirecrackerConfig(ids, hostHard))
	if err != nil {
		return wiring.Adapters{}, fmt.Errorf("%w: %w", options.ErrRealBackendUnavailable, err)
	}
	net, err := buildNetwork(opts.NetworkConfig(ids))
	if err != nil {
		return wiring.Adapters{}, fmt.Errorf("%w: %w", options.ErrRealBackendUnavailable, err)
	}
	kataAgent := KataNewAgent(0)
	return wiring.Adapters{
		Runtime: fc,
		Network: net,
		Store:   store,
		Agent:   kataAgent,
		// The same *artifacts.Store implements the snapshot store: an explicit
		// snapshot is the same reflink into the same tree, under snapshots/<id>.
		Snapshots: store,
		// The same object serves the streaming port: kata.Agent implements
		// command.ExecStreamer (internal/adapters/outbound/runtime/kata/guest/agent.go:144), so one dialler and one exec
		// counter cover both paths.
		StreamAgent: kataAgent,
	}, nil
}
