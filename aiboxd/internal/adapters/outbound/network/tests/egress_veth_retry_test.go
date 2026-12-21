package tests

import (
	"aiboxd/internal/adapters/outbound/network/ports"
	"aiboxd/internal/adapters/outbound/network/testkit"
	"errors"
	"strings"
	"testing"
)

// vethDetailedLine is the shape `ip -d -o link show dev <vh>` prints for a
// veth device whose peer is in another namespace (the @ifN form). The kind
// token "veth" is a whitespace-delimited field.
func vethDetailedLine(name, peer string) []byte {
	return []byte("5: " + name + "@" + peer + ": <BROADCAST,MULTICAST> mtu 1500 qdisc noop state DOWN " +
		"mode DEFAULT group default qlen 1000\\    link/ether 00:00:00:00:00:00 brd ff:ff:ff:ff:ff:ff " +
		"promiscuity 0 minmtu 68 maxmtu 65535 \\    veth addrgenmode eui64\n")
}

// TestEgressRetryAcceptsVerifiedExistingVethPair pins the retry case: a
// duplicated Egress whose veth pair already exists (with the peer already moved
// into the namespace and the addresses and routes already present) must accept
// the verified pair and succeed instead of failing on `ip link add`'s "File
// exists".
func TestEgressRetryAcceptsVerifiedExistingVethPair(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	att := egressAttachOK(t)
	ns := att.NetworkID()
	vh, vg := vethHostName(ns), vethGuestName(ns)
	s := wantSubnetFor(t, ns)
	guestNet := wantedGuestNetwork(t, "sb-1")

	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if out, err := inner(c, n); !errors.Is(err, errNoOpinion) {
			return out, err
		}
		switch {
		case c.Name == "ip" && hasPrefixArgs(c.Args, "link", "add", vh):
			return nil, errors.New("ip: RTNETLINK answers: File exists")
		case c.Name == "ip" && hasPrefixArgs(c.Args, "-d", "-o", "link", "show", "dev", vh):
			return vethDetailedLine(vh, "if7"), nil
		case c.Name == "ip" && hasPrefixArgs(c.Args, "netns", "exec", ns, "ip", "-o", "link", "show", "dev", vg):
			return []byte("6: " + vg + "@if5: <BROADCAST,MULTICAST> mtu 1500 qdisc noop state DOWN\n"), nil
		case c.Name == "ip" && hasPrefixArgs(c.Args, "-o", "link", "show", "dev", vg):
			return nil, errors.New("Device \"" + vg + "\" does not exist.")
		case c.Name == "ip" && hasPrefixArgs(c.Args, "link", "set", vg, "netns", ns):
			return nil, errors.New("Cannot find device \"" + vg + "\"")
		case c.Name == "ip" && hasPrefixArgs(c.Args, "addr", "add", s.HostVethIP+"/30", "dev", vh):
			return nil, errors.New("RTNETLINK answers: File exists")
		case c.Name == "ip" && hasPrefixArgs(c.Args, "netns", "exec", ns, "ip", "addr", "add", s.NetnsVethIP+"/30", "dev", vg):
			return nil, errors.New("RTNETLINK answers: File exists")
		case c.Name == "ip" && hasPrefixArgs(c.Args, "netns", "exec", ns, "ip", "route", "add", "default", "via", s.HostVethIP):
			return nil, errors.New("RTNETLINK answers: File exists")
		case c.Name == "ip" && hasPrefixArgs(c.Args, "route", "add", guestNet, "dev", vh):
			return nil, errors.New("RTNETLINK answers: File exists")
		case c.Name == "ip" && hasPrefixArgs(c.Args, "-4", "route", "show", guestNet):
			return []byte(guestNet + " dev " + vh + " scope link\n"), nil
		}
		return nil, errNoOpinion
	}

	got, err := egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), att)
	if err != nil {
		t.Fatalf("Egress retry with the verified existing veth pair failed: %v", err)
	}
	if got.HostPeer() != vh || got.Uplink() != provenUplink {
		t.Errorf("attachment HostPeer=%q Uplink=%q, want %q and %q",
			got.HostPeer(), got.Uplink(), vh, provenUplink)
	}
}

// TestEgressRefusesForeignNonVethDeviceAtVethName pins that a "File exists"
// from `ip link add` is NOT blindly treated as our own retry: a foreign
// non-veth device holding the veth name is refused with a typed error, is never
// deleted, and no firewall rules are installed.
func TestEgressRefusesForeignNonVethDeviceAtVethName(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	att := egressAttachOK(t)
	ns := att.NetworkID()
	vh := vethHostName(ns)

	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if out, err := inner(c, n); !errors.Is(err, errNoOpinion) {
			return out, err
		}
		switch {
		case c.Name == "ip" && hasPrefixArgs(c.Args, "link", "add", vh):
			return nil, errors.New("ip: RTNETLINK answers: File exists")
		case c.Name == "ip" && hasPrefixArgs(c.Args, "-d", "-o", "link", "show", "dev", vh):
			return []byte("4: " + vh + ": <BROADCAST,NOARP> mtu 1500 qdisc noop state DOWN " +
				"mode DEFAULT group default qlen 1000\\    link/ether 00:11:22:33:44:55 brd ff:ff:ff:ff:ff:ff\n"), nil
		}
		return nil, errNoOpinion
	}

	before := len(rec.Lines())
	_, err := egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), att)
	if err == nil {
		t.Fatal("Egress accepted a non-veth device already holding the veth name")
	}
	if !errors.Is(err, ports.ErrEgress) {
		t.Errorf("Egress error = %v, want it to unwrap to ErrEgress", err)
	}
	msg := strings.ToLower(err.Error())
	for _, want := range []string{strings.ToLower(vh), "collision"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	after := rec.Lines()[before:]
	if findIndex(after, "ip link del "+vh) >= 0 {
		t.Errorf("Egress deleted a foreign device holding %s:\n  %s", vh, strings.Join(after, "\n  "))
	}
	joined := strings.Join(after, "\n")
	if strings.Contains(joined, "-A POSTROUTING") || strings.Contains(joined, "-I FORWARD") {
		t.Errorf("Egress installed firewall rules after refusing a device collision:\n  %s", joined)
	}
}

// TestEgressRefusesVethWhosePeerIsAbsent pins that a veth device at <vh> is
// accepted only when its expected peer <vg> exists in the host or inside the
// sandbox namespace; otherwise the collision is refused and nothing is wired or
// deleted.
func TestEgressRefusesVethWhosePeerIsAbsent(t *testing.T) {
	rec := &testkit.Runner{}
	testkit.UplinkTo(rec)
	testkit.FilterTable(rec)
	att := egressAttachOK(t)
	ns := att.NetworkID()
	vh, vg := vethHostName(ns), vethGuestName(ns)

	inner := rec.Respond
	rec.Respond = func(c testkit.Cmd, n int) ([]byte, error) {
		if out, err := inner(c, n); !errors.Is(err, errNoOpinion) {
			return out, err
		}
		switch {
		case c.Name == "ip" && hasPrefixArgs(c.Args, "link", "add", vh):
			return nil, errors.New("ip: RTNETLINK answers: File exists")
		case c.Name == "ip" && hasPrefixArgs(c.Args, "-d", "-o", "link", "show", "dev", vh):
			return vethDetailedLine(vh, "if7"), nil
		case c.Name == "ip" && hasPrefixArgs(c.Args, "-o", "link", "show", "dev", vg):
			return nil, errors.New("Device \"" + vg + "\" does not exist.")
		case c.Name == "ip" && hasPrefixArgs(c.Args, "netns", "exec", ns, "ip", "-o", "link", "show", "dev", vg):
			return nil, errors.New("Cannot find device \"" + vg + "\"")
		}
		return nil, errNoOpinion
	}

	before := len(rec.Lines())
	_, err := egressSliceAdapter(rec, iptablesBackend).Egress(ctx(), att)
	if err == nil {
		t.Fatal("Egress accepted a veth whose expected peer is absent")
	}
	if !errors.Is(err, ports.ErrEgress) {
		t.Errorf("Egress error = %v, want ErrEgress", err)
	}
	msg := strings.ToLower(err.Error())
	for _, want := range []string{"collision", strings.ToLower(vh), strings.ToLower(vg)} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	after := rec.Lines()[before:]
	if findIndex(after, "ip link del "+vh) >= 0 {
		t.Errorf("Egress deleted the pre-existing device %s:\n  %s", vh, strings.Join(after, "\n  "))
	}
	joined := strings.Join(after, "\n")
	if strings.Contains(joined, "-A POSTROUTING") || strings.Contains(joined, "-I FORWARD") {
		t.Errorf("Egress installed firewall rules after refusing a missing peer:\n  %s", joined)
	}
}

// TestEgressFirstRunDoesNotProbeExistingLinks pins that the first-run path is
// unchanged: when `ip link add` succeeds, no link read-back is emitted.
func TestEgressFirstRunDoesNotProbeExistingLinks(t *testing.T) {
	rec := &testkit.Runner{}
	_, start := egressRecording(t, rec, iptablesBackend)
	lines := rec.Lines()[start:]
	vh := vethHostName("netns-sb-1")
	vg := vethGuestName("netns-sb-1")
	if findIndex(lines, "ip link add "+vh) < 0 {
		t.Fatalf("first-run Egress did not create the veth:\n  %s", strings.Join(lines, "\n  "))
	}
	for _, l := range lines {
		if strings.Contains(l, "link show dev "+vh) || strings.Contains(l, "link show dev "+vg) {
			t.Errorf("first-run Egress probed a link although ip link add succeeded: %q", l)
		}
	}
}
