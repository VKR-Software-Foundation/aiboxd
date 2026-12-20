package testkit

// Proven values, copied field by field from demo/jailer-net/run.sh and written
// as literals so an adapter cannot be made to pass by changing both sides
// together.
//
//	run.sh:52  NETNS=jn-demo
//	run.sh:56  TAP=tap0
//	run.sh:57  GUEST_MAC=aa:fc:00:00:00:01
//	run.sh:58  HOST_IP=10.0.0.1
//	run.sh:59  GUEST_IP=10.0.0.2
//	run.sh:60  RUN_UID=1000
//	run.sh:61  RUN_GID=1000
const (
	ProvenNetNS   = "jn-demo"
	ProvenTAP     = "tap0"
	ProvenGuestIP = "10.0.0.2"
	ProvenHostIP  = "10.0.0.1"
	ProvenPrefix  = 30
	ProvenMAC     = "aa:fc:00:00:00:01"
	ProvenUID     = 1000
	ProvenGID     = 1000
)

// ProvenUplink is the uplink the egress tests pretend is the host's default
// route. A fixture, not a value the adapter knows: production reads it from
// `ip -4 route show default`.
const ProvenUplink = "eth0"

// UplinkRoute is what `ip -4 route show default` prints on a host whose default
// route leaves via ProvenUplink.
const UplinkRoute = "default via 192.168.1.1 dev " + ProvenUplink + " proto dhcp metric 600"

// LinkUp is a TAP that is administratively up on purpose (run.sh:484) but has
// no process holding its tun fd yet: no carrier.
var LinkUp = LinkShowLine(ProvenMAC, "BROADCAST,MULTICAST,UP")

// LinkCarrier is the same link once Firecracker holds the tap fd (run.sh:705).
var LinkCarrier = LinkShowLine(ProvenMAC, "BROADCAST,MULTICAST,UP,LOWER_UP")
