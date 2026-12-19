package main

import "testing"

// A container without CAP_NET_RAW cannot open a raw socket, so `ping` cannot
// run at all. Kata only applies the capability sets the OCI spec names
// (rustjail/src/capabilities.rs, restrict_bounding_set / drop_privileges), so
// the spec is the whole allowlist.
func TestCapabilitiesMatchDockerDefaults(t *testing.T) {
	got := defaultCapabilities()
	names := map[string]bool{}
	for _, c := range got.GetBounding() {
		names[c] = true
	}

	// Moby's default set (daemon/pkg/oci/caps/defaults.go, DefaultCapabilities).
	// The probe's list dropped CAP_NET_RAW and CAP_SYS_ADMIN is not a
	// substitute: ping opens SOCK_RAW, which only CAP_NET_RAW permits.
	for _, want := range []string{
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
	} {
		if !names[want] {
			t.Errorf("bounding set is missing %s; ICMP needs CAP_NET_RAW", want)
		}
	}

	// The probe's four sets must agree: a cap in Bounding but not Effective
	// still cannot open the socket.
	for _, set := range []struct {
		name string
		caps []string
	}{
		{"Effective", got.GetEffective()},
		{"Permitted", got.GetPermitted()},
		{"Inheritable", got.GetInheritable()},
		{"Ambient", got.GetAmbient()},
	} {
		seen := map[string]bool{}
		for _, c := range set.caps {
			seen[c] = true
		}
		for _, c := range got.GetBounding() {
			if !seen[c] {
				t.Errorf("%s set is missing %s; all four must carry the same list", set.name, c)
			}
		}
	}
}

// Exec processes inherit the container's capabilities in rustjail only when
// their own spec carries them, so buildExecProcess must carry the same set.
func TestExecProcessCapabilitiesMatchContainer(t *testing.T) {
	container := buildContainerSpec([]string{"/bin/sh"}, nil)
	exec := buildExecProcess("/bin/sh", []string{"-c", "true"})

	boxed := map[string]bool{}
	for _, c := range container.GetProcess().GetCapabilities().GetBounding() {
		boxed[c] = true
	}
	if !boxed["CAP_NET_RAW"] {
		t.Fatal("container spec lacks CAP_NET_RAW")
	}
	for _, c := range exec.GetCapabilities().GetBounding() {
		if !boxed[c] {
			t.Errorf("exec bounding set has %s but the container does not", c)
		}
	}
	for c := range boxed {
		found := false
		for _, e := range exec.GetCapabilities().GetBounding() {
			if e == c {
				found = true
			}
		}
		if !found {
			t.Errorf("exec bounding set is missing %s", c)
		}
	}
}
