package tests

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// chownCall is one recorded Chown invocation.

// allowStagingChownInUserNS keeps the real Config.Chown active unless this
// process cannot chown to the jailer's RunUID:RunGID, which is the case inside
// `unshare -r`: only uid 0 is mapped, so chown(1000, 1000) fails with EINVAL.
// In that case substitute the chownRecorder seam so tests whose subject is the
// generated config or the staged jail still boot; the ownership contract itself
// is asserted by stage_chown_test.go through that same seam.
func allowStagingChownInUserNS(t *testing.T, h *harness) {
	t.Helper()
	probe := filepath.Join(t.TempDir(), "probe")
	if err := os.WriteFile(probe, nil, 0o644); err != nil {
		t.Fatalf("write chown probe: %v", err)
	}
	cfg := h.rt.Config()
	if err := os.Chown(probe, int(cfg.RunUID), int(cfg.RunGID)); err == nil {
		return
	} else {
		t.Logf("chown to %d:%d is unavailable (%v); using the chown seam for staging",
			cfg.RunUID, cfg.RunGID, err)
	}
	rec := &chownRecorder{}
	h.rt.SetChown(rec.chown)
}

// Boot writes the proven fc.json key by key, stages the jail, and passes the proven jailer argv in order.

// TestBootWritesTheProvenConfig asserts the generated config key by key
// against the fc.json heredoc written by the "writing fc.json with
// chroot-relative paths" step in demo/jailer-net/run.sh. Spawning a process is
// not evidence that the VMM was configured correctly; this file is.
func TestBootWritesTheProvenConfig(t *testing.T) {
	h := newHarness(t, nil)
	allowStagingChownInUserNS(t, h)
	// With a writable drive, so vdb's proven values are asserted too; the
	// stateless variant is covered by TestBootStagesNoWritableDriveWhenTheSpecHasNone.
	spec := h.withWritable(t)
	if _, err := h.rt.Boot(context.Background(), spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	cfg := h.config(t)

	boot := object(t, cfg["boot-source"], "boot-source")
	if got := boot["kernel_image_path"]; got != provenKernel {
		t.Errorf("boot-source.kernel_image_path = %v, want %q (run.sh fc.json boot-source.kernel_image_path)", got, provenKernel)
	}
	if got := boot["boot_args"]; got != provenBootArgs {
		t.Errorf("boot-source.boot_args = %v, want %q (run.sh fc.json boot-source.boot_args)", got, provenBootArgs)
	}

	drives := array(t, cfg["drives"], "drives")
	if len(drives) != 2 {
		t.Fatalf("drives has %d entries, want exactly 2: vda root + vdb writable (run.sh fc.json drives array)", len(drives))
	}
	wantDrives := []struct {
		id       string
		path     string
		isRoot   bool
		readOnly bool
		line     string
	}{
		{id: "vda", path: provenRootFS, isRoot: true, readOnly: true, line: "run.sh fc.json drives vda entry"},
		{id: "vdb", path: provenArtifact, isRoot: false, readOnly: false, line: "run.sh fc.json drives vdb entry"},
	}
	for i, want := range wantDrives {
		d := object(t, drives[i], "drives["+want.id+"]")
		if got := d["drive_id"]; got != want.id {
			t.Errorf("drives[%d].drive_id = %v, want %q (%s)", i, got, want.id, want.line)
		}
		if got := d["path_on_host"]; got != want.path {
			t.Errorf("drives[%d].path_on_host = %v, want %q: chroot-relative (%s)", i, got, want.path, want.line)
		}
		if got := d["is_root_device"]; got != want.isRoot {
			t.Errorf("drives[%d].is_root_device = %v, want %v (%s)", i, got, want.isRoot, want.line)
		}
		if got := d["is_read_only"]; got != want.readOnly {
			t.Errorf("drives[%d].is_read_only = %v, want %v (%s)", i, got, want.readOnly, want.line)
		}
	}

	mc := object(t, cfg["machine-config"], "machine-config")
	if got := mc["vcpu_count"]; got != float64(h.spec.VCPUs) {
		t.Errorf("machine-config.vcpu_count = %v, want %d from the spec (run.sh fc.json machine-config.vcpu_count)", got, h.spec.VCPUs)
	}
	if got := mc["mem_size_mib"]; got != float64(h.spec.MemoryMiB) {
		t.Errorf("machine-config.mem_size_mib = %v, want %d from the spec (run.sh fc.json machine-config.mem_size_mib)", got, h.spec.MemoryMiB)
	}
	// The brief asks for smt:false "if the demo sets it". It does not
	// (the run.sh fc.json machine-config block omits smt), so the field is
	// absent rather than invented.
	if _, present := mc["smt"]; present {
		t.Errorf("machine-config has an smt key; the proven config does not (the run.sh fc.json machine-config block omits smt)")
	}

	nic := array(t, cfg["network-interfaces"], "network-interfaces")
	if len(nic) != 1 {
		t.Fatalf("network-interfaces has %d entries, want 1 (run.sh fc.json network-interfaces array)", len(nic))
	}
	net := object(t, nic[0], "network-interfaces[0]")
	if got := net["iface_id"]; got != "eth0" {
		t.Errorf("network-interfaces[0].iface_id = %v, want eth0 (run.sh fc.json network-interfaces[0].iface_id)", got)
	}
	if got := net["host_dev_name"]; got != h.spec.Network.TAP() {
		t.Errorf("network-interfaces[0].host_dev_name = %v, want %q from the attachment", got, h.spec.Network.TAP())
	}
	if got := net["guest_mac"]; got != h.spec.Network.MAC() {
		t.Errorf("network-interfaces[0].guest_mac = %v, want %q from the attachment", got, h.spec.Network.MAC())
	}

	vsock := object(t, cfg["vsock"], "vsock")
	if got := vsock["guest_cid"]; got != float64(3) {
		t.Errorf("vsock.guest_cid = %v, want 3 (run.sh fc.json vsock.guest_cid)", got)
	}
	if got := vsock["uds_path"]; got != provenUDS {
		t.Errorf("vsock.uds_path = %v, want %q (run.sh fc.json vsock.uds_path)", got, provenUDS)
	}

	serial := object(t, cfg["serial"], "serial")
	if got := serial["serial_out_path"]; got != provenSerial {
		t.Errorf("serial.serial_out_path = %v, want %q (run.sh fc.json serial.serial_out_path)", got, provenSerial)
	}
}

// TestBootStagesTheJail mirrors what the chroot staging step in run.sh puts in
// the jail before the VMM starts. The config's paths are chroot-relative, so a
// file that was not copied into the jail simply does not exist at boot.
func TestBootStagesTheJail(t *testing.T) {
	h := newHarness(t, nil)
	allowStagingChownInUserNS(t, h)
	h.spec.WritablePath = writeFile(t, t.TempDir(), "artifact.ext4", "ext4-bytes")
	if _, err := h.rt.Boot(context.Background(), h.spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	jail := filepath.Join(h.sandboxDir, "root")
	for _, name := range []string{"vmlinux", "rootfs.erofs", "artifact.ext4", "fc.json"} {
		if _, err := os.Stat(filepath.Join(jail, name)); err != nil {
			t.Errorf("jail is missing %s: %v", name, err)
		}
	}
	// The writable drive is opened read-write by the VMM, so the staged copy
	// must be writable (run.sh chmods artifact.ext4 to 0644 in the staging step).
	info, err := os.Stat(filepath.Join(jail, "artifact.ext4"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0o200 == 0 {
		t.Errorf("staged artifact.ext4 mode %v is not writable by its owner", info.Mode().Perm())
	}
}

// TestBootStagesNoWritableDriveWhenTheSpecHasNone pins the stateless case: a
// spec with no WritablePath must not produce a vdb whose path_on_host does not
// exist inside the jail.
func TestBootStagesNoWritableDriveWhenTheSpecHasNone(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.rt.Boot(context.Background(), h.spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	drives := array(t, h.config(t)["drives"], "drives")
	if len(drives) != 1 {
		t.Fatalf("drives has %d entries, want only vda when WritablePath is empty", len(drives))
	}
	if got := object(t, drives[0], "drives[0]")["drive_id"]; got != "vda" {
		t.Fatalf("drives[0].drive_id = %v, want vda", got)
	}
}

// TestBootPassesTheProvenJailerArgs pins the argument set and its order
// against the jailer argv in run.sh.
func TestBootPassesTheProvenJailerArgs(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.rt.Boot(context.Background(), h.spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	argv := h.readArgv(t)

	// "<path>" marks the two slots whose value is configured rather than
	// literal; they are checked separately below.
	want := []string{
		"--id", h.spec.SandboxID, // run.sh jailer argv: --id "$SB"
		"--exec-file", "<exec>", // run.sh jailer argv: --exec-file "$FC"
		"--uid", "1000", // run.sh jailer argv: --uid "$RUN_UID"
		"--gid", "1000", // run.sh jailer argv: --gid "$RUN_GID"
		// Per-VM cgroup args (default-on, v2): memory.max from MemoryMiB,
		// cpu.max from VCPUs * period, pids.max from config, parent aiboxd.
		"--cgroup-version", "2",
		"--cgroup", "memory.max=268435456",
		"--cgroup", "cpu.max=200000 100000",
		"--cgroup", "pids.max=1024",
		"--parent-cgroup", "aiboxd",
		"--chroot-base-dir", h.rt.Config().ChrootBase, // run.sh jailer argv: --chroot-base-dir "$JAIL_BASE"
		"--netns", "/var/run/netns/netns-sb-1", // run.sh jailer argv: --netns "/var/run/netns/$NETNS"
		"--resource-limit", "no-file=4096", // run.sh jailer argv: --resource-limit no-file=4096
		"--",                        // run.sh jailer argv: "--" separator
		"--config-file", "/fc.json", // run.sh jailer argv: --config-file /fc.json
		"--no-api", // run.sh jailer argv: --no-api
	}
	if len(argv) != len(want) {
		t.Fatalf("jailer argv has %d args, want %d:\n%q", len(argv), len(want), argv)
	}
	for i, w := range want {
		if w == "<exec>" {
			if got := argv[i]; got != h.rt.Config().ExecPath {
				t.Errorf("argv[%d] (--exec-file) = %q, want %q", i, got, h.rt.Config().ExecPath)
			}
			continue
		}
		if argv[i] != w {
			t.Errorf("argv[%d] = %q, want %q (run.sh order)\nfull argv: %q", i, argv[i], w, argv)
		}
	}
}

// TestSetResourceLimitReachesTheNextLaunch: a reloaded vmm-no-file budget is
// handed to the NEXT jailer launch, not only stored on the booter's config.
func TestSetResourceLimitReachesTheNextLaunch(t *testing.T) {
	h := newHarness(t, nil)
	h.rt.SetResourceLimit("no-file=1234")
	if _, err := h.rt.Boot(context.Background(), h.spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	argv := h.readArgv(t)
	found := false
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "--resource-limit" {
			found = true
			if argv[i+1] != "no-file=1234" {
				t.Errorf("--resource-limit = %q, want no-file=1234", argv[i+1])
			}
		}
	}
	if !found {
		t.Fatalf("jailer argv has no --resource-limit: %q", argv)
	}
}

// TestBootDoesNotPartitionTheWritableDrive: the demo boots the raw ext4 as a
// whole block device (the run.sh fc.json vdb path_on_host is /artifact.ext4).
// A "p1" suffix or a /dev/ node there would silently boot a partition table
// that does not exist.
func TestBootDoesNotPartitionTheWritableDrive(t *testing.T) {
	h := newHarness(t, nil)
	allowStagingChownInUserNS(t, h)
	h.spec.WritablePath = writeFile(t, t.TempDir(), "alpine.ext4", "ext4-bytes")
	if _, err := h.rt.Boot(context.Background(), h.spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	drives := array(t, h.config(t)["drives"], "drives")
	d := object(t, drives[1], "drives[1]")
	got, _ := d["path_on_host"].(string)
	if got != provenArtifact {
		t.Fatalf("drives[1].path_on_host = %q, want the raw image %q", got, provenArtifact)
	}
	if strings.HasPrefix(got, provenArtifact+"p") || strings.HasPrefix(got, "/dev/") {
		t.Fatalf("drives[1].path_on_host = %q is a partition or block device, want a raw filesystem image", got)
	}
	if d["is_read_only"] != false {
		t.Fatalf("drives[1].is_read_only = %v, want false (run.sh fc.json drives vdb is_read_only false)", d["is_read_only"])
	}
}
