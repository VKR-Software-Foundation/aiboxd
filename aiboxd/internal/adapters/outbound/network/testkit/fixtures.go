package testkit

// ProvenMAC is copied field by field from demo/jailer-net/run.sh and written as
// a literal so an adapter cannot be made to pass by changing both sides
// together.
//
//	run.sh  GUEST_MAC=aa:fc:00:00:00:01
const ProvenMAC = "aa:fc:00:00:00:01"

// ProvenUplink is the uplink the egress tests pretend is the host's default
// route. A fixture, not a value the adapter knows: production reads it from
// `ip -4 route show default`.
const ProvenUplink = "eth0"

// UplinkRoute is what `ip -4 route show default` prints on a host whose default
// route leaves via ProvenUplink.
const UplinkRoute = "default via 192.168.1.1 dev " + ProvenUplink + " proto dhcp metric 600"

// LinkCarrier is the link once Firecracker holds the tap fd (run.sh's LOWER_UP check).
var LinkCarrier = LinkShowLine(ProvenMAC, "BROADCAST,MULTICAST,UP,LOWER_UP")
