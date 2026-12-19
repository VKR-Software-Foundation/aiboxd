package main

import (
	"path/filepath"
	"testing"

	"aiboxd/internal/adapters/firecracker"
	"aiboxd/internal/adapters/network"
)

// TestVMIDsFeedBothAdapters is the uid/gid drift guard.
//
// firecracker.Config.RunUID/RunGID and network.Config.VMMUID/VMMGID are read by
// two different adapters, and only their agreement is correct: the jailer drops
// the VMM to RunUID, and the TAP is created owned by VMMUID (run.sh:479-484,
// :641-642). If the two disagree the kernel refuses TUNSETIFF with EPERM inside
// the VMM, the guest boots with no NIC, and it reads as a guest bug — which is
// why the wiring reads the flags ONCE and passes the same value twice.
//
// The test is written from the other side too: it asserts the parsed flag
// reached BOTH constructors, so a wiring that passed o.vmmUID to one and a
// literal (or a re-read) to the other fails here.
func TestVMIDsFeedBothAdapters(t *testing.T) {
	o := realFlagSet(t,
		"-backend=real",
		"-vmm-uid=612",
		"-vmm-gid=613",
	)

	ids := o.newVMIDs()
	if ids.uid != 612 || ids.gid != 613 {
		t.Fatalf("newVMIDs() = %d:%d, want the parsed 612:613", ids.uid, ids.gid)
	}

	fc := o.firecrackerConfig(ids, 1048576)
	net := o.networkConfig(ids)

	if fc.RunUID != net.VMMUID {
		t.Errorf("firecracker.Config.RunUID = %d but network.Config.VMMUID = %d; the jailer "+
			"drops the VMM to %d while the TAP is owned by %d, so the VMM cannot attach to "+
			"its own NIC and the guest boots with no network",
			fc.RunUID, net.VMMUID, fc.RunUID, net.VMMUID)
	}
	if fc.RunGID != net.VMMGID {
		t.Errorf("firecracker.Config.RunGID = %d but network.Config.VMMGID = %d", fc.RunGID, net.VMMGID)
	}
	if fc.RunUID != 612 || net.VMMUID != 612 {
		t.Errorf("uid did not reach both constructors: fc.RunUID=%d net.VMMUID=%d, want 612",
			fc.RunUID, net.VMMUID)
	}
	if fc.RunGID != 613 || net.VMMGID != 613 {
		t.Errorf("gid did not reach both constructors: fc.RunGID=%d net.VMMGID=%d, want 613",
			fc.RunGID, net.VMMGID)
	}
}

// TestVMIDDefaultsAreTheDemos pins the defaults to the values the proven demo
// uses, read from demo/jailer-net/run.sh:64-65 (RUN_UID=1000, RUN_GID=1000).
//
// A default is not decoration here: -backend=real with no -vmm-uid must produce
// a TAP owner and a jailer uid that match the demo's, or the first privileged
// run fails in a way nobody has seen before.
func TestVMIDDefaultsAreTheDemos(t *testing.T) {
	o := realFlagSet(t)
	ids := o.newVMIDs()
	if ids.uid != 1000 || ids.gid != 1000 {
		t.Fatalf("default vmm ids = %d:%d, want the demo's RUN_UID/RUN_GID 1000:1000 "+
			"(demo/jailer-net/run.sh:64-65)", ids.uid, ids.gid)
	}
}

// TestNetworkConfigUsesTheProductionRunner: the real backend must exec real
// commands. A nil Runner makes network.New refuse the config (its first check),
// so plugging in a test runner by accident would fail startup — this asserts
// the production value is chosen, not merely that the field is set.
func TestNetworkConfigUsesTheProductionRunner(t *testing.T) {
	o := realFlagSet(t, "-backend=real")
	var _ network.Runner = o.networkConfig(o.newVMIDs()).Runner
	if _, ok := o.networkConfig(o.newVMIDs()).Runner.(network.ExecRunner); !ok {
		t.Fatalf("network.Config.Runner = %T, want network.ExecRunner in production",
			o.networkConfig(o.newVMIDs()).Runner)
	}
}

// TestDefaultSettingsAreTheAssetRootsOwn pins that the four asset settings are
// the asset root's four relative paths, and that the flag set resolves them
// against that root — not against the working directory, which is the defect
// backend_assetroot_test.go covers from the other side.
//
// The option values are therefore ABSOLUTE: resolution happens when the flag
// set is built, so nothing downstream (the adapters, the startup summary, a
// status report) sees a path a chdir could move.
//
// MUTATION: register the defaults as the raw relative strings and resolve them
// in requireAsset → the defaults are relative here, red.
func TestDefaultSettingsAreTheAssetRootsOwn(t *testing.T) {
	root := t.TempDir()
	withAssetsRoot(t, root)
	chdir(t, t.TempDir())

	o := realFlagSet(t)
	cfg := o.firecrackerConfig(o.newVMIDs(), 1048576)
	want := map[string]string{
		"-jailer":      filepath.Join(root, filepath.FromSlash(demoJailerRel)),
		"-firecracker": filepath.Join(root, filepath.FromSlash(demoFirecrackerRel)),
	}
	if cfg.JailerPath != want["-jailer"] {
		t.Errorf("jailer default = %q, want %q", cfg.JailerPath, want["-jailer"])
	}
	if cfg.ExecPath != want["-firecracker"] {
		t.Errorf("firecracker default = %q, want %q", cfg.ExecPath, want["-firecracker"])
	}
	if o.kernelPath.value != filepath.Join(root, filepath.FromSlash(demoKernelRel)) {
		t.Errorf("kernel default = %q, want the asset root's %q", o.kernelPath.value, demoKernelRel)
	}
	if o.rootFSPath.value != filepath.Join(root, filepath.FromSlash(demoRootFSRel)) {
		t.Errorf("rootfs default = %q, want the asset root's %q", o.rootFSPath.value, demoRootFSRel)
	}
	// The demo's constants must be the ones the adapters' defaults assume.
	var _ firecracker.Config = cfg
}
