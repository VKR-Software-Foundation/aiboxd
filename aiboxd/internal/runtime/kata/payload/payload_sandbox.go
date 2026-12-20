package payload

import (
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"fmt"
)

// CreateSandbox builds the CreateSandbox request for a sandbox that resolves
// through resolvers.
//
// resolvers are the ADDRESSES the composition root chose — -dns, AIBOXD_DNS,
// or what it derived from the host's resolv.conf — in the guest's fallback
// order. They are not a package default any more: the hardcoded
// `publicResolver = "1.1.1.1"` meant the guest's resolver was decided here, out
// of the operator's reach, and the only symptom of it being wrong was
// `wget: bad address 'httpbin.org'`.
//
// An empty list PANICS, because every caller of this form has constant, non-empty
// values and a panic cannot be silently swallowed into a DNS-less request; code
// that can supply nothing must call CreateSandboxChecked and handle the error. A
// sandbox with no resolver boots Ready and fails at the first name lookup, which
// is the broken-but-healthy case this change exists to remove.
//
// kata-agent writes CreateSandboxRequest.dns to
// /run/kata-containers/sandbox/resolv.conf and bind-mounts it onto the guest's
// /etc/resolv.conf (src/agent/src/network.rs setup_guest_dns). Each entry is
// joined verbatim into that file, so each one is already a complete resolv.conf
// directive and not a bare address.
//
// CreateSandboxRequest has no Interfaces or Routes field (agent.pb.go:2015-2037:
// Hostname, Dns, Storages, SandboxPidns, SandboxId, GuestHookPath,
// KernelModules), which is why the network is pushed afterwards by the separate
// UpdateInterface and UpdateRoutes RPCs. Nothing here may invent such a field.
func CreateSandbox(sandboxID, hostname string, resolvers ...string) *agentgrpc.CreateSandboxRequest {
	req, err := CreateSandboxChecked(sandboxID, hostname, resolvers)
	if err != nil {
		panic(err)
	}
	return req
}

// CreateSandboxChecked is CreateSandbox for callers that must fail rather than
// panic: it refuses an empty resolver list.
//
// The refusal is HERE and not in the agent adapter so no builder can construct a
// DNS-less request at all.
func CreateSandboxChecked(sandboxID, hostname string, resolvers []string) (*agentgrpc.CreateSandboxRequest, error) {
	if len(resolvers) == 0 {
		return nil, fmt.Errorf("create sandbox %q: no resolver: the guest would have an "+
			"empty resolv.conf and every name lookup would fail with \"bad address\"", sandboxID)
	}
	return &agentgrpc.CreateSandboxRequest{
		Hostname:  hostname,
		SandboxId: sandboxID,
		Storages:  []*agentgrpc.Storage{},
		Dns:       resolverEntries(resolvers),
	}, nil
}

// resolverEntries is the resolv.conf directive list for resolvers, and it always
// returns a slice of its own: a caller that mutates the request cannot change
// what the next sandbox receives, and the caller's slice cannot change this one.
//
// It performs no validation and no filtering: the addresses were checked where
// they were chosen, and rewriting them here would hide a rejected value behind a
// silently shorter list.
func resolverEntries(resolvers []string) []string {
	entries := make([]string, len(resolvers))
	for i, addr := range resolvers {
		entries[i] = "nameserver " + addr
	}
	return entries
}
