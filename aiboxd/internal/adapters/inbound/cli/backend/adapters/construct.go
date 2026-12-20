package adapters

import (
	"fmt"

	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/outbound/artifacts"
	"aiboxd/internal/adapters/outbound/network"
	"aiboxd/internal/adapters/outbound/runtime/firecracker"
	"aiboxd/internal/adapters/outbound/runtime/kata"
	cmdp "aiboxd/internal/domain/command"
)

// This file is the constructor seams: one function per adapter, so the adapter's
// own validation error is returned verbatim rather than reworded by the wiring.

func ArtifactsNew(cfg artifacts.Config) (*artifacts.Store, error) {
	s, err := artifacts.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("construct the artifact store: %w", err)
	}
	return s, nil
}

// firecrackerNew and ArtifactsNew are the other two constructor seams, for the
// same reason as buildNetwork: main's wiring returns the adapter's error without
// rewording it, so a rejected config says which field was wrong.
func firecrackerNew(cfg firecracker.Config) (*firecracker.Runtime, error) {
	rt, err := firecracker.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("construct the firecracker runtime: %w", err)
	}
	return rt, nil
}

// buildNetwork is the constructor call, kept out of the wiring function so the
// adapter's own validation error is returned verbatim.
func buildNetwork(cfg network.Config) (*network.Network, error) {
	n, err := network.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("construct the network adapter: %w", err)
	}
	return n, nil
}

// KataNewAgent is the guest agent. guestPort 0 means kata-agent's own default,
// which is what a deployed guest matches.
func KataNewAgent(guestPort uint32) *kata.Agent { return kata.NewAgent(guestPort) }

// StdinWriter selects the cmdp.StdinWriter for the backend, or nil when the
// backend has no guest.
//
// It is FileSystem's twin, and for the same reason: the in-memory fake has no
// guest, so a wired writer there would let the stdin route report bytesWritten
// for data that never reached a process.
func StdinWriter(backendName string, agent cmdp.GuestAgent) cmdp.StdinWriter {
	if backendName != options.BackendReal {
		return nil
	}
	w, ok := agent.(cmdp.StdinWriter)
	if !ok {
		return nil
	}
	return w
}
