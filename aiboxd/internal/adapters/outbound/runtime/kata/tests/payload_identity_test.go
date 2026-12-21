package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	"testing"
)

// TestPayloadExportsTheAgentIdentityConstants pins the single exported source
// for the ttrpc service name and the one real container id, so guest and
// provision cannot drift into separate literals.
func TestPayloadExportsTheAgentIdentityConstants(t *testing.T) {
	if got := payload.AgentService; got != "grpc.AgentService" {
		t.Errorf("payload.AgentService = %q, want %q", got, "grpc.AgentService")
	}
	if got := payload.ContainerID; got != "ctr-1" {
		t.Errorf("payload.ContainerID = %q, want %q", got, "ctr-1")
	}
}
