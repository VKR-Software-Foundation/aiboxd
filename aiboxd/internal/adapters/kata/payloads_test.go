package kata

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"aiboxd/internal/adapters/kata/protocols"
	agentgrpc "aiboxd/internal/adapters/kata/protocols/grpc"
	"aiboxd/internal/domain"
	"aiboxd/internal/ports"
)

// testAttachment is the canonical /30 the demo ran: guest .2, host TAP .1.
// The MAC is the one Firecracker was configured with in the demo
// (aa:fc:00:00:00:01), so a payload built from it is byte-identical in that
// field to the working run.
func testAttachment() domain.Attachment {
	return domain.Attachment{
		NetworkID: "netns-sb-1",
		TAP:       "tap0",
		IP:        "10.0.0.2",
		PrefixLen: 30,
		MAC:       "aa:fc:00:00:00:01",
	}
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
		_, err := guestInterfaceFor(domain.Attachment{
			NetworkID: "netns-sb-1",
			TAP:       "tap0",
			IP:        "10.0.0.2/30",
			PrefixLen: 30,
			MAC:       "aa:fc:00:00:00:01",
		})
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
	// takes a domain.Attachment, which carries no MTU, so the only way to get
	// 0 is a builder bug. This asserts the invariant directly.
	t.Run("zero_mtu_cannot_be_constructed", func(t *testing.T) {
		if _, err := guestInterfaceFor(domain.Attachment{
			NetworkID: "netns-sb-1",
			TAP:       "tap0",
			IP:        "10.0.0.2",
			PrefixLen: 30,
			MAC:       "aa:fc:00:00:00:01",
			// Deliberately no way to pass an MTU: the payload's MTU is a
			// constant. Assert the constant itself so a zero edit fails here.
		}); err != nil {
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
// Firecracker config and this payload both consume domain.Attachment.MAC, so
// neither may derive it separately. A payload that invented its own MAC would
// pass a self-consistent test and send a MAC the guest NIC does not have.
func TestUpdateInterfaceHwAddrIsTheAttachmentMAC(t *testing.T) {
	att := testAttachment()
	att.MAC = "02:00:de:ad:be:ef" // deliberately not the demo MAC

	req := UpdateInterface(att)

	if got := req.Interface.HwAddr; got != att.MAC {
		t.Fatalf("Interface.HwAddr = %q, want the attachment's %q", got, att.MAC)
	}
	if strings.Contains(req.Interface.String(), att.TAP) {
		t.Errorf("payload carries the host TAP name %q; the agent parses HwAddr as a MAC", att.TAP)
	}
}

// wantCapabilities is copied verbatim from demo/agent-probe/spec.go, which is
// Moby's DefaultCapabilities and the list that made the guest ping work. It is
// written out again here on purpose: the test must hold its own copy, or
// deleting a capability from both the builder and the test's source would
// silently agree.
var wantCapabilities = []string{
	"CAP_CHOWN",
	"CAP_DAC_OVERRIDE",
	"CAP_FSETID",
	"CAP_FOWNER",
	"CAP_MKNOD",
	"CAP_NET_RAW",
	"CAP_SETGID",
	"CAP_SETUID",
	"CAP_SETFCAP",
	"CAP_SETPCAP",
	"CAP_NET_BIND_SERVICE",
	"CAP_SYS_CHROOT",
	"CAP_KILL",
	"CAP_AUDIT_WRITE",
}

// TestCapabilitySetIsExactlyMobyDefaults asserts set equality, not mere
// presence: removing CAP_NET_RAW must fail. That omission was the cause of the
// demo's silent ICMP failure, because rustjail's restrict_bounding_set drops
// every capability the spec does not name.
func TestCapabilitySetIsExactlyMobyDefaults(t *testing.T) {
	caps := mustSpec(t).Process.Capabilities
	if caps == nil {
		t.Fatal("Process.Capabilities is nil; the agent applies no sets and everything is dropped")
	}

	if got, want := sortedCopy(caps.Bounding), sortedCopy(wantCapabilities); !reflect.DeepEqual(got, want) {
		t.Fatalf("bounding set = %v, want exactly Moby defaults %v\nmissing: %v\nextra: %v",
			got, want, difference(want, got), difference(got, want))
	}

	// The exact defect: CAP_NET_RAW absent must fail even though the rest are
	// present. A set-equality test that only checked presence of CAP_CHOWN
	// would pass while ping could not open SOCK_RAW.
	if !contains(caps.Bounding, "CAP_NET_RAW") {
		t.Fatal("CAP_NET_RAW is missing; the guest cannot open SOCK_RAW and ping fails silently on stdout")
	}
}

// TestAllFiveCapabilitySetsAgree pins that all five OCI sets carry the same
// list. Kata only applies the sets the spec names, so a set left nil is a set
// the container does not have, regardless of what Bounding says.
func TestAllFiveCapabilitySetsAgree(t *testing.T) {
	caps := mustSpec(t).Process.Capabilities
	if caps == nil {
		t.Fatal("Process.Capabilities is nil")
	}

	sets := map[string][]string{
		"Bounding":    caps.Bounding,
		"Effective":   caps.Effective,
		"Inheritable": caps.Inheritable,
		"Permitted":   caps.Permitted,
		"Ambient":     caps.Ambient,
	}
	want := sortedCopy(wantCapabilities)

	names := []string{"Bounding", "Effective", "Inheritable", "Permitted", "Ambient"}
	for _, name := range names {
		got := sets[name]
		if got == nil {
			t.Errorf("%s set is nil; kata applies only the sets the spec names", name)
			continue
		}
		if g := sortedCopy(got); !reflect.DeepEqual(g, want) {
			t.Errorf("%s set = %v, want %v", name, g, want)
		}
	}
}

// TestCapabilitiesAppearInTheEncodedBytes closes the hole a struct-level
// assertion leaves open: a builder that sets Capabilities on one object but
// sends another, or a Process built without the field, would still look right
// in memory. This marshals the real requests and looks for the names in the
// wire bytes.
func TestCapabilitiesAppearInTheEncodedBytes(t *testing.T) {
	att := testAttachment()

	create, err := proto.Marshal(CreateContainer("sb-1", "c-1", att, nil))
	if err != nil {
		t.Fatalf("marshal CreateContainerRequest: %v", err)
	}
	exec, err := proto.Marshal(ExecProcess("sb-1", "c-1", "e-1", ports.Command{
		Path: "/bin/sh", Args: []string{"-c", "true"},
	}))
	if err != nil {
		t.Fatalf("marshal ExecProcessRequest: %v", err)
	}

	for _, tc := range []struct {
		name string
		body []byte
	}{
		{"CreateContainerRequest", create},
		{"ExecProcessRequest", exec},
	} {
		for _, cap := range wantCapabilities {
			if !bytes.Contains(tc.body, []byte(cap)) {
				t.Errorf("%s encoded bytes do not contain %q; the capability is in the struct but not on the wire", tc.name, cap)
			}
		}
	}

	// And the reverse: a capability that was never sent must not appear, so a
	// builder cannot pass by padding the list.
	for _, unwanted := range []string{"CAP_SYS_ADMIN", "CAP_SYS_PTRACE"} {
		if bytes.Contains(create, []byte(unwanted)) {
			t.Errorf("CreateContainerRequest encoded bytes contain %q, which is not in the Moby default set", unwanted)
		}
	}
}

// TestSpecIsBuiltInExactlyOnePlace parses this package's own source and fails
// if an &agentgrpc.Spec{...} literal appears in more than one function. This is
// the guard that stops the capability list being re-typed elsewhere: a second
// spec literal is how the demo's list drifted.
func TestSpecIsBuiltInExactlyOnePlace(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}

	fset := token.NewFileSet()
	type site struct {
		file string
		fn   string
		line int
	}
	var sites []site

	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if isSpecLiteral(lit) {
					sites = append(sites, site{file: name, fn: fn.Name.Name, line: fset.Position(lit.Pos()).Line})
				}
				return true
			})
		}
	}

	if len(sites) != 1 {
		var where []string
		for _, s := range sites {
			where = append(where, filepath.Base(s.file)+":"+itoa(s.line)+" in "+s.fn)
		}
		t.Fatalf("found %d OCI Spec literals, want exactly 1: %v\n"+
			"a second literal is how the capability list gets re-typed and diverges",
			len(sites), where)
	}
	if got := sites[0].fn; got != "containerSpec" {
		t.Fatalf("the single Spec literal is in %s, want containerSpec", got)
	}
}

// TestSecondContainerCarriesSandboxPidns pins the correction that made exec
// work: ExecProcess needs a pid namespace that has a path, which exists only
// after a pause container has registered one. Without SandboxPidns the agent
// got EINVAL joining pidns, then ENOMEM forking from its multithreaded runtime.
func TestSecondContainerCarriesSandboxPidns(t *testing.T) {
	att := testAttachment()

	pause := PauseContainer("sb-1")
	if pause.SandboxPidns {
		t.Error("pause container sets SandboxPidns; it is the one that CREATES the namespace")
	}
	if got := pause.ContainerId; got != PauseContainerID {
		t.Errorf("pause ContainerId = %q, want %q", got, PauseContainerID)
	}

	real := CreateContainer("sb-1", "c-1", att, nil)
	if !real.SandboxPidns {
		t.Fatal("CreateContainer does not set SandboxPidns; ExecProcess would fail with EINVAL joining pidns")
	}
	if real.OCI == nil || real.OCI.Process == nil {
		t.Fatal("CreateContainer carries no OCI process")
	}
	// The spec must not name a pid namespace of its own: the point of
	// SandboxPidns is that the agent injects a path-bearing one.
	if real.OCI.Linux != nil {
		for _, ns := range real.OCI.Linux.Namespaces {
			if ns.Type == "pid" {
				t.Errorf("OCI spec carries a pid namespace (%+v); the agent must inject the sandbox one", ns)
			}
		}
	}
}

// TestCreateSandboxRequestHasNoInterfacesField is a reflection assertion that
// the builder returns only fields the proto actually has. An earlier design
// for this step asserted CreateSandboxRequest carries Interfaces and Routes; it
// does not, and those are the separate UpdateInterface/UpdateRoutes RPCs.
func TestCreateSandboxRequestHasNoInterfacesField(t *testing.T) {
	typ := reflect.TypeOf(agentgrpc.CreateSandboxRequest{})
	for _, banned := range []string{"Interfaces", "Routes", "Interface"} {
		if _, ok := typ.FieldByName(banned); ok {
			t.Errorf("CreateSandboxRequest suddenly has a %q field; the payload split is no longer valid", banned)
		}
	}

	req := CreateSandbox("sb-1", "kata-demo", "203.0.113.9")
	if req == nil {
		t.Fatal("CreateSandbox returned nil")
	}
	// Everything set must be a field the descriptor knows about, or the value
	// silently does not reach the wire.
	if req.ProtoReflect().Descriptor().FullName() != "grpc.CreateSandboxRequest" {
		t.Errorf("unexpected descriptor %q", req.ProtoReflect().Descriptor().FullName())
	}
	if got := req.SandboxId; got != "sb-1" {
		t.Errorf("SandboxId = %q, want %q", got, "sb-1")
	}
	if got := req.Hostname; got != "kata-demo" {
		t.Errorf("Hostname = %q, want %q", got, "kata-demo")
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
		t.Fatalf("hostAddress(%d) = error %v, want the host side %q", att.PrefixLen, err, hostAddr)
	}
	if got != hostAddr {
		t.Fatalf("hostAddress(%d) = %q, want %q", att.PrefixLen, got, hostAddr)
	}

	for _, prefix := range []int{29, 24, 31, 32, 0} {
		name := fmt.Sprintf("prefix_%d", prefix)
		t.Run(name, func(t *testing.T) {
			bad := testAttachment()
			bad.PrefixLen = prefix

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
		if got := out.Interface.HwAddr; got != att.MAC {
			t.Errorf("HwAddr = %q, want %q", got, att.MAC)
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

// mustSpec builds the container spec for an image that names /bin/sh with no
// caller override. It is the shape the payload helpers see in production, and
// it fails the test rather than returning a half-built spec.
func mustSpec(t *testing.T) *agentgrpc.Spec {
	t.Helper()
	spec, err := containerSpec(domain.ImageConfig{Entrypoint: []string{"/bin/sh"}}, specRequest{})
	if err != nil {
		t.Fatalf("containerSpec(/bin/sh) = %v", err)
	}
	return spec
}

func mustRoundTrip[T proto.Message](t *testing.T, in, out T) {
	t.Helper()
	body, err := proto.Marshal(in)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := proto.Unmarshal(body, out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
}

// isSpecLiteral reports whether lit is a composite literal of the OCI Spec
// type, written either as agentgrpc.Spec or unqualified Spec.
func isSpecLiteral(lit *ast.CompositeLit) bool {
	switch t := lit.Type.(type) {
	case *ast.SelectorExpr:
		return t.Sel.Name == "Spec"
	case *ast.Ident:
		return t.Name == "Spec"
	}
	return false
}

// sortedCopy returns a sorted copy so set comparison does not depend on order.
func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// difference returns the elements of a that are absent from b.
func difference(a, b []string) []string {
	seen := make(map[string]bool, len(b))
	for _, s := range b {
		seen[s] = true
	}
	var out []string
	for _, s := range a {
		if !seen[s] {
			out = append(out, s)
		}
	}
	return out
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}

// itoa avoids importing strconv only for error formatting.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
