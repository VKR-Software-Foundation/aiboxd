package main

import (
	"strings"
	"testing"
)

// TestJailerNoFileDerivation is the whole rule: configured if non-zero, else
// min(hostHard, ceiling).
//
// The table carries the two cases that make each half of the expression necessary:
// a host hard limit BELOW the ceiling (the host wins) and one ABOVE it (the ceiling
// wins). A derivation that ignored either term passes one row and fails the other.
//
// MUTATION: ignore ceiling (return min(hostHard, configured)) -> red on the row where
// ceiling binds.
// MUTATION: ignore hostHard (return ceiling) -> red on the row where the host binds.
func TestJailerNoFileDerivation(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		configured, ceiling, hard uint64
		want                      uint64
	}{
		{name: "configured wins over everything", configured: 4096, ceiling: 1048576, hard: 100, want: 4096},
		{name: "derived, ceiling binds", configured: 0, ceiling: 1024, hard: 1048576, want: 1024},
		{name: "derived, host binds", configured: 0, ceiling: 1048576, hard: 4096, want: 4096},
		{name: "derived, equal", configured: 0, ceiling: 8192, hard: 8192, want: 8192},
		{name: "derived, default ceiling on a huge host", configured: 0, ceiling: 1048576, hard: 4294967296, want: 1048576},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := jailerNoFile(tc.configured, tc.ceiling, tc.hard); got != tc.want {
				t.Errorf("jailerNoFile(%d, %d, %d) = %d, want %d",
					tc.configured, tc.ceiling, tc.hard, got, tc.want)
			}
		})
	}
}

// TestVMMNoFileFlagsAreRegistered pins the pair on `run`'s set with the documented
// defaults: 0 (derive) and 1048576.
func TestVMMNoFileFlagsAreRegistered(t *testing.T) {
	fs := newFlagSet()
	registerFlags(fs)
	for name, wantDef := range map[string]string{
		"vmm-no-file":         "0",
		"vmm-no-file-ceiling": "1048576",
	} {
		f := fs.Lookup(name)
		if f == nil {
			t.Fatalf("-%s is not registered on the run flag set", name)
		}
		if f.DefValue != wantDef {
			t.Errorf("-%s default = %q, want %q", name, f.DefValue, wantDef)
		}
	}
}

// TestJailerNoFileCrossCheckRefusesAboveTheHardLimit: the jailer may not be given
// more descriptors than the daemon itself may hold. The error names BOTH numbers and
// BOTH flags, because the fix depends on which one the operator meant.
//
// MUTATION: invert the comparison (fail when jailer < hard) -> the legal EQUAL case
// below reds.
func TestJailerNoFileCrossCheckRefusesAboveTheHardLimit(t *testing.T) {
	err := checkJailerNoFile(5000, 4096, "-vmm-no-file", "-vmm-no-file-ceiling")
	if err == nil {
		t.Fatal("a jailer limit of 5000 above a hard limit of 4096 was accepted")
	}
	for _, want := range []string{"5000", "4096", "-vmm-no-file", "-vmm-no-file-ceiling"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not contain %q: %v", want, err)
		}
	}
}

// TestJailerNoFileCrossCheckAllowsEqual is the boundary: equal is legal.
//
// MUTATION: `<` becomes `<=` -> red.
func TestJailerNoFileCrossCheckAllowsEqual(t *testing.T) {
	if err := checkJailerNoFile(4096, 4096, "-vmm-no-file", "-vmm-no-file-ceiling"); err != nil {
		t.Fatalf("a jailer limit equal to the hard limit was refused: %v", err)
	}
	if err := checkJailerNoFile(4095, 4096, "-vmm-no-file", "-vmm-no-file-ceiling"); err != nil {
		t.Fatalf("a jailer limit below the hard limit was refused: %v", err)
	}
}

// TestFirecrackerConfigCarriesTheDerivedLimit: the adapter's ResourceLimit must be
// "no-file=<n>" built from the derivation, not the adapter's own default.
//
// MUTATION: leave ResourceLimit empty in firecrackerConfig -> the adapter's
// defaultResourceLimit ("no-file=4096") appears instead -> red.
func TestFirecrackerConfigCarriesTheDerivedLimit(t *testing.T) {
	o := &options{
		jailerPath:       inputValue{value: "/usr/bin/jailer", from: provided{from: sourceFlag}},
		execPath:         inputValue{value: "/usr/bin/firecracker", from: provided{from: sourceFlag}},
		chrootBase:       "/var/lib/aiboxd/jail",
		netNSDir:         "/var/run/netns",
		vmmNoFile:        0,
		vmmNoFileCeiling: 2048,
	}
	cfg := o.firecrackerConfig(vmmIDs{uid: 1000, gid: 1000}, 99)
	if got, want := cfg.ResourceLimit, "no-file=99"; got != want {
		t.Errorf("ResourceLimit = %q, want %q", got, want)
	}
}
