package tests

import (
	"aiboxd/internal/adapters/inbound/cli/options"
	"strings"
	"testing"
)

// These tests pin `run`'s two VMM no-file flags and their wiring. They live HERE,
// with the flag set they register on, and only the DERIVATION they feed lives in
// internal/adapters/outbound/host/install: the rule is host policy, the flags are the command's.

// TestVMMNoFileFlagsAreRegistered pins the pair on `run`'s set with the documented
// defaults: 0 (derive) and 1048576.
func TestVMMNoFileFlagsAreRegistered(t *testing.T) {
	fs := options.NewFlagSet()
	options.RegisterFlags(fs)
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
// more descriptors than the daemon itself may hold. The error names BOTH numbers
// and BOTH flags, because the fix depends on which one the operator meant.
//
// MUTATION: invert the comparison (fail when jailer < hard) -> the legal EQUAL
// case below reds.
func TestJailerNoFileCrossCheckRefusesAboveTheHardLimit(t *testing.T) {
	err := options.CheckJailerNoFile(5000, 4096, "-vmm-no-file", "-vmm-no-file-ceiling")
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
	if err := options.CheckJailerNoFile(4096, 4096, "-vmm-no-file", "-vmm-no-file-ceiling"); err != nil {
		t.Fatalf("a jailer limit equal to the hard limit was refused: %v", err)
	}
	if err := options.CheckJailerNoFile(4095, 4096, "-vmm-no-file", "-vmm-no-file-ceiling"); err != nil {
		t.Fatalf("a jailer limit below the hard limit was refused: %v", err)
	}
}

// TestFirecrackerConfigCarriesTheDerivedLimit: the adapter's ResourceLimit must be
// "no-file=<n>" built from the derivation, not the adapter's own default.
//
// MUTATION: leave ResourceLimit empty in firecrackerConfig -> the adapter's
// defaultResourceLimit ("no-file=4096") appears instead -> red.
func TestFirecrackerConfigCarriesTheDerivedLimit(t *testing.T) {
	o := options.NewFlagSetOptions()
	o.Options.ExecPath.Value = "/usr/bin/firecracker"
	o.Options.JailerPath.Value = "/usr/bin/jailer"
	o.Options.KernelPath.Value = ""
	o.Options.RootFSPath.Value = ""
	o.Options.ChrootBase = "/var/lib/aiboxd/jail"
	o.Options.NetNSDir = "/var/run/netns"
	o.Options.VMMNoFile = 0
	o.Options.VMMNoFileCeiling = 2048
	o.Options.VMMUID = 1000
	o.Options.VMMGID = 1000
	cfg := o.FirecrackerConfig(o.NewVMIDs(), 99)
	if got, want := cfg.ResourceLimit, "no-file=99"; got != want {
		t.Errorf("ResourceLimit = %q, want %q", got, want)
	}
}
