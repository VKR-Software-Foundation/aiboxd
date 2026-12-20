package payload

import (
	"aiboxd/internal/runtime/kata/protocols"
	agentgrpc "aiboxd/internal/runtime/kata/protocols/grpc"
	"aiboxd/internal/sandbox/model"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// This slice's white-box tests are split by BEHAVIOUR, not by source file: each
// file below is named for the behaviour it asserts.
// The payload tests assert the exact protobuf the adapter emits, and the spec
// tests pin the container spec built from the image config — both are reached
// through package-private builders (defaultContainerArgs, buildSpec,
// defaultEnv). They are grouped here by behaviour, not by source file.

// ==== from spec_image_test.go ====
// assertSpecOK builds a spec and reports the error instead of taking the test
// down, so each test can assert both the shape and the failure mode.

// mustAttachment constructs the spec's attachment, failing loudly rather than
// silently handing a builder the zero value.
func mustAttachment(spec model.AttachmentSpec) model.Attachment {
	att, err := model.NewAttachment(spec)
	if err != nil {
		panic("mustAttachment: " + err.Error())
	}
	return att
}

// The network payloads: eth0's device, address, mtu and hwaddr, the default route, and the host address's /30 requirement.

// ==== from payloads_test.go ====
// testAttachment is the canonical /30 the demo ran: guest .2, host TAP .1.
// The MAC is the one Firecracker was configured with in the demo
// (aa:fc:00:00:00:01), so a payload built from it is byte-identical in that
// field to the working run.
func testAttachment() model.Attachment {
	att, err := model.NewAttachment(model.AttachmentSpec{
		NetworkID: "netns-sb-1",
		TAP:       "tap0",
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       "aa:fc:00:00:00:01",
	})
	if err != nil {
		panic("testAttachment: " + err.Error())
	}
	return att
}

// hostAddr is the host side of the /30, which UpdateRoutes uses as the default
// gateway. It is derived in the test from the attachment the same way the
// builder does, and the assertion below pins the result to 10.0.0.1.
const hostAddr = "10.0.0.1"

// TestUpdateInterfaceDeviceAndNameAreEth0 pins the two name fields. The agent
// does not read Device, but it does read Name (rename target and compare key),
// and the proven demo payload sets both, so both are asserted.
func TestUpdateInterfaceDeviceAndNameAreEth0(t *testing.T) {
	req := UpdateInterface(testAttachment())

	if req.Interface == nil {
		t.Fatal("UpdateInterfaceRequest.Interface is nil; the agent would receive an empty message")
	}
	if got := req.Interface.Device; got != "eth0" {
		t.Errorf("Interface.Device = %q, want %q", got, "eth0")
	}
	if got := req.Interface.Name; got != "eth0" {
		t.Errorf("Interface.Name = %q, want %q (the agent renames the link to this)", got, "eth0")
	}
}

// TestUpdateInterfaceAddressIsBareIPWithDecimalMask pins the split of the /30
// across types.IPAddress.Address and .Mask.
//
// The agent parses Address with IpAddr::from_str and Mask with
// str::parse::<u8> (kata-containers 4.4.0 src/agent/src/netlink.rs), so a
// prefixed address or a dotted netmask is a runtime error, not a style choice.
func TestUpdateInterfaceAddressIsBareIPWithDecimalMask(t *testing.T) {
	req := UpdateInterface(testAttachment())

	if len(req.Interface.IPAddresses) != 1 {
		t.Fatalf("len(IPAddresses) = %d, want 1", len(req.Interface.IPAddresses))
	}
	got := req.Interface.IPAddresses[0]
	if got.Address != "10.0.0.2" {
		t.Errorf("IPAddresses[0].Address = %q, want the bare %q", got.Address, "10.0.0.2")
	}
	if got.Mask != "30" {
		t.Errorf("IPAddresses[0].Mask = %q, want the decimal %q", got.Mask, "30")
	}
	if got.Family != protocols.IPFamily_v4 {
		t.Errorf("IPAddresses[0].Family = %v, want %v", got.Family, protocols.IPFamily_v4)
	}

	// The parser names are asserted, not merely the values: a future edit that
	// lets a bad prefix through must fail here naming the agent's own parser.
	t.Run("rejects_prefixed_address", func(t *testing.T) {
		_, err := guestInterfaceFor(mustAttachment(model.AttachmentSpec{
			NetworkID: "netns-sb-1",
			TAP:       "tap0",
			IP:        "10.0.0.2/30",
			PrefixLen: 30,
			MAC:       "aa:fc:00:00:00:01",
		}))
		if err == nil {
			t.Fatal("a prefixed address was accepted; kata-agent would fail with invalid IP address syntax")
		}
		if !strings.Contains(err.Error(), "IpAddr::from_str") {
			t.Errorf("error %q does not name the agent's parser IpAddr::from_str", err)
		}
	})

	t.Run("rejects_dotted_netmask", func(t *testing.T) {
		if err := validateMask("255.255.255.252"); err == nil {
			t.Fatal("a dotted netmask was accepted; kata-agent parses Mask with str::parse::<u8>")
		} else if !strings.Contains(err.Error(), "parse::<u8>") {
			t.Errorf("error %q does not name the agent's parser str::parse::<u8>", err)
		}
	})
}

// TestUpdateInterfaceMtuIs1500 pins the MTU the demo sent. The agent applies
// Interface.Mtu with `.mtu(iface.mtu as _)` unconditionally, so the value is
// not optional; 0 reached the kernel as IFLA_MTU 0 and returned EINVAL.
func TestUpdateInterfaceMtuIs1500(t *testing.T) {
	req := UpdateInterface(testAttachment())

	if got := req.Interface.Mtu; got != 1500 {
		t.Errorf("Interface.Mtu = %d, want 1500", got)
	}

	// Zero must be impossible to construct, not merely unlikely: the builder
	// takes a model.Attachment, which carries no MTU, so the only way to get
	// 0 is a builder bug. This asserts the invariant directly.
	t.Run("zero_mtu_cannot_be_constructed", func(t *testing.T) {
		if _, err := guestInterfaceFor(mustAttachment(model.AttachmentSpec{
			NetworkID: "netns-sb-1",
			TAP:       "tap0",
			IP:        "10.0.0.2",
			PrefixLen: 30,
			MAC:       "aa:fc:00:00:00:01",
			// Deliberately no way to pass an MTU: the payload's MTU is a
			// constant. Assert the constant itself so a zero edit fails here.
		})); err != nil {
			t.Fatalf("valid attachment rejected: %v", err)
		}
		if guestMTU == 0 {
			t.Fatal("guestMTU is 0; the agent would apply IFLA_MTU 0 and return EINVAL (os error 22)")
		}
		if v, err := guestMTUValue(); err != nil || v != 1500 {
			t.Fatalf("guestMTUValue() = %d, %v; want 1500, nil", v, err)
		}
	})
}

// TestUpdateInterfaceHwAddrIsTheAttachmentMAC is the cross-adapter pin. The
// Firecracker config and this payload both consume model.Attachment.MAC, so
// neither may derive it separately. A payload that invented its own MAC would
// pass a self-consistent test and send a MAC the guest NIC does not have.
func TestUpdateInterfaceHwAddrIsTheAttachmentMAC(t *testing.T) {
	att := mustAttachment(model.AttachmentSpec{
		NetworkID: "netns-sb-1",
		TAP:       "tap0",
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       "02:00:de:ad:be:ef", // deliberately not the demo MAC
	})

	req := UpdateInterface(att)

	if got := req.Interface.HwAddr; got != att.MAC() {
		t.Fatalf("Interface.HwAddr = %q, want the attachment's %q", got, att.MAC())
	}
	if strings.Contains(req.Interface.String(), att.TAP()) {
		t.Errorf("payload carries the host TAP name %q; the agent parses HwAddr as a MAC", att.TAP())
	}
}

// TestRoutePayloadIsDefaultViaHost pins the only route the guest needs: a
// default route through the host side of the /30.
func TestRoutePayloadIsDefaultViaHost(t *testing.T) {
	req, err := UpdateRoutes(testAttachment())
	if err != nil {
		t.Fatalf("UpdateRoutes(/30) = error %v, want a default route via the host", err)
	}

	if req.Routes == nil || len(req.Routes.Routes) != 1 {
		t.Fatalf("Routes = %v, want exactly one route", req.Routes)
	}
	r := req.Routes.Routes[0]
	if r.Dest != "0.0.0.0/0" {
		t.Errorf("Dest = %q, want %q", r.Dest, "0.0.0.0/0")
	}
	if r.Gateway != hostAddr {
		t.Errorf("Gateway = %q, want the host side of the /30 %q", r.Gateway, hostAddr)
	}
	if r.Device != "eth0" {
		t.Errorf("Device = %q, want %q", r.Device, "eth0")
	}
	if r.Family != protocols.IPFamily_v4 {
		t.Errorf("Family = %v, want %v", r.Family, protocols.IPFamily_v4)
	}
}

// TestHostAddressRejectsNonSlash30 pins both directions of hostAddress: the
// /30 that has exactly one unambiguous other end, and every prefix that does
// not.
//
// A prefix other than /30 used to return "" silently, and that "" went
// straight into Route.Gateway. kata-agent parses the gateway with
// IpAddr::from_str, so the empty string failed inside the guest, far from the
// cause — and a default route with no gateway is not a route. The error must
// therefore name the prefix it received and say what is supported.
func TestHostAddressRejectsNonSlash30(t *testing.T) {
	// The success direction: the host is the other usable address of the /30.
	att := testAttachment()
	got, err := hostAddress(att)
	if err != nil {
		t.Fatalf("hostAddress(%d) = error %v, want the host side %q", att.PrefixLen(), err, hostAddr)
	}
	if got != hostAddr {
		t.Fatalf("hostAddress(%d) = %q, want %q", att.PrefixLen(), got, hostAddr)
	}

	for _, prefix := range []int{29, 24, 31, 32, 0} {
		name := fmt.Sprintf("prefix_%d", prefix)
		t.Run(name, func(t *testing.T) {
			bad, err := model.NewAttachment(model.AttachmentSpec{
				NetworkID: "netns-sb-1",
				TAP:       "tap0",
				IP:        "10.0.0.2",
				PrefixLen: prefix,
				MAC:       "aa:fc:00:00:00:01",
			})
			if err != nil {
				t.Fatalf("NewAttachment(prefix %d): %v", prefix, err)
			}

			addr, err := hostAddress(bad)
			if err == nil {
				t.Fatalf("hostAddress(%d) = %q, nil; an unsupported prefix must be a named "+
					"error, not a silent empty gateway", prefix, addr)
			}
			if addr != "" {
				t.Errorf("hostAddress(%d) returned %q alongside its error; no address is allocated "+
					"for an unsupported prefix", prefix, addr)
			}
			if !strings.Contains(err.Error(), strconv.Itoa(prefix)) {
				t.Errorf("error %q does not name the prefix %d it received", err, prefix)
			}
			if !strings.Contains(err.Error(), "/30") {
				t.Errorf("error %q does not say that only /30 is supported", err)
			}

			// The propagation: the route payload must fail rather than carry an
			// empty Gateway into the guest.
			req, err := UpdateRoutes(bad)
			if err == nil {
				t.Fatalf("UpdateRoutes(/%d) = %+v, nil; the route must fail loudly instead of "+
					"sending an empty Gateway", prefix, req)
			}
			if req != nil {
				t.Errorf("UpdateRoutes(/%d) returned a request alongside its error; a partially "+
					"built route is how an empty gateway reaches the wire", prefix)
			}
			if !strings.Contains(err.Error(), strconv.Itoa(prefix)) {
				t.Errorf("UpdateRoutes error %q does not name the prefix %d it received", err, prefix)
			}
		})
	}
}

// TestStoragePointsAtDevVdb pins the rootfs device. Firecracker exposes the
// container image as the second virtio-mmio drive, /dev/vdb; /dev/vda is the
// guest rootfs, so pointing here at vda would try to reformat the OS.
func TestStoragePointsAtDevVdb(t *testing.T) {
	st := ContainerStorage()

	if st.Source != "/dev/vdb" {
		t.Errorf("Storage.Source = %q, want %q", st.Source, "/dev/vdb")
	}
	if st.Driver != "mmioblk" {
		t.Errorf("Storage.Driver = %q, want %q", st.Driver, "mmioblk")
	}
	if st.Fstype != "ext4" {
		t.Errorf("Storage.Fstype = %q, want %q", st.Fstype, "ext4")
	}
	if st.MountPoint != containerRootfsMount {
		t.Errorf("Storage.MountPoint = %q, want %q", st.MountPoint, containerRootfsMount)
	}

	// The spec's Root.Path must agree with where the storage mounts: the agent
	// bind-mounts Root.Path into the bundle and does not reinterpret it.
	if got := mustSpec(t).Root.Path; got != st.MountPoint {
		t.Errorf("Spec.Root.Path = %q, want the storage MountPoint %q", got, st.MountPoint)
	}

	// And the container request must actually carry it.
	req := CreateContainer("sb-1", "c-1", testAttachment(), nil)
	if len(req.Storages) != 1 || req.Storages[0].Source != "/dev/vdb" {
		t.Errorf("CreateContainerRequest.Storages = %v, want one /dev/vdb storage", req.Storages)
	}
}

// TestPayloadsRoundTripThroughProtobuf proves the payload is really in the
// bytes: each request is marshalled and unmarshalled, and the values must
// survive unchanged.
func TestPayloadsRoundTripThroughProtobuf(t *testing.T) {
	att := testAttachment()

	t.Run("update_interface", func(t *testing.T) {
		in := UpdateInterface(att)
		out := &agentgrpc.UpdateInterfaceRequest{}
		mustRoundTrip(t, in, out)

		if got := out.Interface.Mtu; got != 1500 {
			t.Errorf("Mtu = %d, want 1500", got)
		}
		if got := out.Interface.HwAddr; got != att.MAC() {
			t.Errorf("HwAddr = %q, want %q", got, att.MAC())
		}
		if got := out.Interface.IPAddresses[0].Address; got != "10.0.0.2" {
			t.Errorf("Address = %q, want 10.0.0.2", got)
		}
		if got := out.Interface.IPAddresses[0].Mask; got != "30" {
			t.Errorf("Mask = %q, want 30", got)
		}
	})

	t.Run("update_routes", func(t *testing.T) {
		in, err := UpdateRoutes(att)
		if err != nil {
			t.Fatalf("UpdateRoutes(/30): %v", err)
		}
		out := &agentgrpc.UpdateRoutesRequest{}
		mustRoundTrip(t, in, out)

		if got := out.Routes.Routes[0].Gateway; got != hostAddr {
			t.Errorf("Gateway = %q, want %q", got, hostAddr)
		}
	})

	t.Run("create_sandbox", func(t *testing.T) {
		in := CreateSandbox("sb-1", "kata-demo", "203.0.113.9")
		out := &agentgrpc.CreateSandboxRequest{}
		mustRoundTrip(t, in, out)

		if out.SandboxId != "sb-1" || out.Hostname != "kata-demo" {
			t.Errorf("round-tripped %+v, want sandbox sb-1 / kata-demo", out)
		}
	})

	t.Run("create_container", func(t *testing.T) {
		in := CreateContainer("sb-1", "c-1", att, nil)
		out := &agentgrpc.CreateContainerRequest{}
		mustRoundTrip(t, in, out)

		if !out.SandboxPidns {
			t.Error("SandboxPidns did not survive the round trip")
		}
		if len(out.OCI.Process.Capabilities.Bounding) != len(wantCapabilities) {
			t.Errorf("round-tripped %d capabilities, want %d",
				len(out.OCI.Process.Capabilities.Bounding), len(wantCapabilities))
		}
	})

	t.Run("pause_container", func(t *testing.T) {
		in := PauseContainer("sb-1")
		out := &agentgrpc.CreateContainerRequest{}
		mustRoundTrip(t, in, out)

		if out.ContainerId != PauseContainerID {
			t.Errorf("ContainerId = %q, want %q", out.ContainerId, PauseContainerID)
		}
	})
}

// ---- helpers ---------------------------------------------------------------
