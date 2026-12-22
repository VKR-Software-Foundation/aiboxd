package tests

import (
	bootconfig "aiboxd/internal/adapters/outbound/runtime/firecracker/boot/config"
	"strings"
	"testing"
)

// TestBootArgsAreByteIdenticalOnAmd64 pins the proven amd64 boot_args: the
// x86_64 boot path must not change when the arm64-specific argument is added.
func TestBootArgsAreByteIdenticalOnAmd64(t *testing.T) {
	if got := bootconfig.BootArgs("amd64"); got != provenBootArgs {
		t.Fatalf("BootArgs(amd64) = %q, want the proven amd64 boot_args %q", got, provenBootArgs)
	}
}

// TestBootArgsPrependKeepBootconOnArm64 pins the aarch64 boot_args: Firecracker's
// getting-started flow prepends keep_bootcon so early boot messages survive
// before the console driver binds, while the rest of the proven argument list
// (including console=ttyS0 for the FDT ns16550a serial) stays intact.
func TestBootArgsPrependKeepBootconOnArm64(t *testing.T) {
	got := bootconfig.BootArgs("arm64")
	want := "keep_bootcon " + provenBootArgs
	if got != want {
		t.Fatalf("BootArgs(arm64) = %q, want %q", got, want)
	}
	if !strings.HasPrefix(got, "keep_bootcon console=ttyS0 ") {
		t.Errorf("BootArgs(arm64) = %q, want keep_bootcon first and console=ttyS0 kept", got)
	}
	if strings.Contains(got, "ttyAMA0") {
		t.Errorf("BootArgs(arm64) = %q names ttyAMA0; the Firecracker FDT serial is ns16550a (ttyS0)", got)
	}
	fields := strings.Fields(got)
	for _, token := range []string{
		"keep_bootcon",
		"console=ttyS0",
		"root=/dev/vda",
		"ro",
		"rootfstype=erofs",
		"init=/sbin/init",
		"agent.log_vport=1025",
		"agent.log=debug",
		"panic=1",
	} {
		found := false
		for _, f := range fields {
			if f == token {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("BootArgs(arm64) = %q is missing %q", got, token)
		}
	}
}
