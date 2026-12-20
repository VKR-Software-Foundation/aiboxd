package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	agentgrpc "aiboxd/internal/adapters/outbound/runtime/kata/protocols/grpc"
	"aiboxd/internal/domain/sandbox/ports"
	"aiboxd/internal/shared/image"
	"testing"
)

// testGuestSpec is a GuestSpec with values that are distinguishable from every
// machine-derived value the adapter could accidentally use.
//
// ImageConfig is non-zero because the real container is now BUILT from it:
// CreateContainerFromImage refuses an image with no command, which is correct
// (an empty argv reaches the guest as a failure that names nothing). The argv
// here is the same placeholder shell CreateContainer used to substitute, so the
// RPC-sequence assertions keep describing the proven request.
func testGuestSpec() ports.GuestSpec {
	return ports.GuestSpec{
		SandboxID:   "sb-1",
		Hostname:    "sb-1",
		Network:     testAttachment(),
		ImageConfig: image.ImageConfig{Cmd: []string{"/bin/sh", "-c", "echo container-created"}},
		// DNS is set because Provision REFUSES a spec without resolvers (a guest
		// with an empty resolv.conf fails every name lookup). The value is a
		// documentation address, not a resolver this suite reaches: the stub
		// agent only records the request.
		DNS: []string{"203.0.113.9"},
	}
}

// realContainerCreate returns the LAST CreateContainerRequest the stub agent
// received. Provision creates the pause container first and the real one second,
// so the last request is the container the image describes.
func realContainerCreate(t *testing.T, stub *testAgent) *agentgrpc.CreateContainerRequest {
	t.Helper()
	stub.mu.Lock()
	defer stub.mu.Unlock()
	var last *agentgrpc.CreateContainerRequest
	for _, c := range stub.calls {
		if c.method != "CreateContainer" {
			continue
		}
		req, ok := c.req.(*agentgrpc.CreateContainerRequest)
		if !ok {
			t.Fatalf("CreateContainer received %T", c.req)
		}
		last = req
	}
	if last == nil {
		t.Fatalf("the agent never received CreateContainer; got %v", stub.methodsLocked())
	}
	if last.GetContainerId() == payload.PauseContainerID {
		t.Fatalf("the last CreateContainer was the pause container; the real container was "+
			"never created (calls: %v)", stub.methodsLocked())
	}
	return last
}
