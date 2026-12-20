package network

import (
	"testing"

	"aiboxd/internal/infra/network/naming"
)

// The proven values, copied field by field from demo/jailer-net/run.sh and
// written as literals here so the adapter cannot be made to pass by changing
// both sides together.
//
//	run.sh:52  NETNS=jn-demo
//	run.sh:56  TAP=tap0
//	run.sh:57  GUEST_MAC=aa:fc:00:00:00:01
//	run.sh:58  HOST_IP=10.0.0.1
//	run.sh:59  GUEST_IP=10.0.0.2
//	run.sh:60  RUN_UID=1000
//	run.sh:61  RUN_GID=1000

// Proven values from demo/jailer-net/run.sh, shared by the attach, detach, naming and reconcile suites.

const (
	provenNetNS   = "jn-demo"
	provenTAP     = "tap0"
	provenGuestIP = "10.0.0.2"
	provenHostIP  = "10.0.0.1"
	provenPrefix  = 30
	provenMAC     = "aa:fc:00:00:00:01"
	provenUID     = 1000
	provenGID     = 1000
)

// wantSubnetFor returns the addresses the naming slice derives for id, failing
// the test if it cannot. It is a helper only so each test reads as one
// expression.
func wantSubnetFor(t *testing.T, id string) naming.Subnet {
	t.Helper()
	s, err := naming.SubnetFor(id)
	if err != nil {
		t.Fatalf("naming.SubnetFor(%q): %v", id, err)
	}
	return s
}
