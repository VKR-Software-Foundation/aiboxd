package tests

import (
	"aiboxd/internal/adapters/outbound/runtime/kata/payload"
	"net"
	"strings"
	"testing"
)

// The resolvers reach the create request and the spec, are copied not aliased, and are refused when absent.

// TestCreateSandboxCarriesTheResolversItWasGiven is the fix for the hardcoded
// resolver.
//
// MUTATION: going back to a package-level default (the old
// resolverEntries()/publicResolver pair) — the Dns list then holds 1.1.1.1 (or
// whatever the constant says) instead of the addresses passed in, and both
// assertions below redden.
func TestCreateSandboxCarriesTheResolversItWasGiven(t *testing.T) {
	entries := []string{"203.0.113.9", "198.51.100.7"}
	req, err := payload.CreateSandboxChecked("sb-1", "kata-demo", entries)
	if err != nil {
		t.Fatalf("CreateSandboxChecked: %v", err)
	}

	want := []string{"nameserver 203.0.113.9", "nameserver 198.51.100.7"}
	if len(req.Dns) != len(want) {
		t.Fatalf("Dns = %v, want %v: the agent writes these verbatim to the guest's "+
			"resolv.conf", req.Dns, want)
	}
	for i := range want {
		if req.Dns[i] != want[i] {
			t.Errorf("Dns[%d] = %q, want %q (order is the guest's fallback order)", i, req.Dns[i], want[i])
		}
	}
	if strings.Contains(strings.Join(req.Dns, " "), "1.1.1.1") {
		t.Error("Dns still carries the old hardcoded 1.1.1.1; the resolver is the caller's " +
			"decision now")
	}
}

// TestCreateSandboxCopiesTheResolverList: a caller that mutates the slice it
// passed cannot change what a request built afterwards (or the caller's own
// slice) contains.
//
// MUTATION: storing the caller's slice directly — mutating `entries` then shows
// up in `req.Dns`, and mutating the request shows up in `entries`.
func TestCreateSandboxCopiesTheResolverList(t *testing.T) {
	entries := []string{"203.0.113.9"}
	req, err := payload.CreateSandboxChecked("sb-1", "kata-demo", entries)
	if err != nil {
		t.Fatalf("CreateSandboxChecked: %v", err)
	}

	entries[0] = "198.51.100.7"
	if req.Dns[0] != "nameserver 203.0.113.9" {
		t.Fatalf("Dns = %v after the caller mutated its slice; the request must own its copy",
			req.Dns)
	}
	if entries[0] != "198.51.100.7" {
		t.Fatalf("the caller's slice is %v after the builder copied it; the two must not "+
			"share storage in either direction", entries)
	}
}

// TestCreateSandboxRefusesToBuildWithoutAResolver: an empty resolver list is a
// builder error, not an empty Dns list.
//
// MUTATION: returning a request with no Dns for every caller — the sandbox then
// boots Ready with no resolv.conf and fails at the first name lookup, which is
// precisely the original defect.
func TestCreateSandboxRefusesToBuildWithoutAResolver(t *testing.T) {
	_, err := payload.CreateSandboxChecked("sb-1", "kata-demo", nil)
	if err == nil {
		t.Fatal("CreateSandboxChecked accepted no resolver; a guest with an empty Dns list " +
			"fails every name lookup with \"bad address\"")
	}
	if !strings.Contains(err.Error(), "resolver") {
		t.Errorf("error %q does not say what is missing", err)
	}
}

// TestResolverEntriesAreCompleteDirectives pins the one thing the mechanism got
// right: each entry is a whole resolv.conf line, because kata-agent joins the
// list verbatim and adds no keyword.
//
// MUTATION: emitting bare addresses ("203.0.113.9"), which the guest writes as a
// line with no directive and ignores.
func TestResolverEntriesAreCompleteDirectives(t *testing.T) {
	req, err := payload.CreateSandboxChecked("sb-1", "kata-demo", []string{"203.0.113.9", "198.51.100.7"})
	if err != nil {
		t.Fatalf("CreateSandboxChecked: %v", err)
	}
	for _, entry := range req.GetDns() {
		fields := strings.Fields(entry)
		if len(fields) != 2 || fields[0] != "nameserver" {
			t.Errorf("entry %q is not a complete `nameserver <ip>` directive", entry)
		}
		if net.ParseIP(fields[1]) == nil {
			t.Errorf("entry %q names something that is not an IP", entry)
		}
	}
	// Resolvers are passed through verbatim: no loopback filtering, no
	// rewriting. That decision belongs to the caller, and a silent filter here
	// would let a rejected value reach the guest as "no resolver".
	loopbackReq, err := payload.CreateSandboxChecked("sb-1", "kata-demo", []string{"127.0.0.1", "127.0.0.53", "203.0.113.9"})
	if err != nil {
		t.Fatalf("CreateSandboxChecked(loopback): %v", err)
	}
	want := []string{"nameserver 127.0.0.1", "nameserver 127.0.0.53", "nameserver 203.0.113.9"}
	got := loopbackReq.GetDns()
	if len(got) != len(want) {
		t.Fatalf("Dns = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Dns[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}
