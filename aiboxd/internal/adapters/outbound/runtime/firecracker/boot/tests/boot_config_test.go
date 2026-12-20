package tests

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// chownCall is one recorded Chown invocation.

// Boot writes the proven fc.json key by key, stages the jail, and passes the proven jailer argv in order.

// TestBootWritesTheProvenConfig asserts the generated config key by key
// against demo/jailer-net/run.sh:400-439. Spawning a process is not evidence
// that the VMM was configured correctly; this file is.
func TestBootWritesTheProvenConfig(t *testing.T) {
	h := newHarness(t, nil)
	// With a writable drive, so vdb's proven values are asserted too; the
	// stateless variant is covered by TestBootStagesNoWritableDriveWhenTheSpecHasNone.
	spec := h.withWritable(t)
	if _, err := h.rt.Boot(context.Background(), spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	cfg := h.config(t)

	boot := object(t, cfg["boot-source"], "boot-source")
	if got := boot["kernel_image_path"]; got != provenKernel {
		t.Errorf("boot-source.kernel_image_path = %v, want %q (run.sh:403)", got, provenKernel)
	}
	if got := boot["boot_args"]; got != provenBootArgs {
		t.Errorf("boot-source.boot_args = %v, want %q (run.sh:404)", got, provenBootArgs)
	}

	drives := array(t, cfg["drives"], "drives")
	if len(drives) != 2 {
		t.Fatalf("drives has %d entries, want exactly 2: vda root + vdb writable (run.sh:406-419)", len(drives))
	}
	wantDrives := []struct {
		id       string
		path     string
		isRoot   bool
		readOnly bool
		line     string
	}{
		{id: "vda", path: provenRootFS, isRoot: true, readOnly: true, line: "run.sh:408-412"},
		{id: "vdb", path: provenArtifact, isRoot: false, readOnly: false, line: "run.sh:414-418"},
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
		t.Errorf("machine-config.vcpu_count = %v, want %d from the spec (run.sh:421)", got, h.spec.VCPUs)
	}
	if got := mc["mem_size_mib"]; got != float64(h.spec.MemoryMiB) {
		t.Errorf("machine-config.mem_size_mib = %v, want %d from the spec (run.sh:422)", got, h.spec.MemoryMiB)
	}
	// The brief asks for smt:false "if the demo sets it". It does not
	// (run.sh:420-423), so the field is absent rather than invented.
	if _, present := mc["smt"]; present {
		t.Errorf("machine-config has an smt key; the proven config does not (run.sh:420-423)")
	}

	nic := array(t, cfg["network-interfaces"], "network-interfaces")
	if len(nic) != 1 {
		t.Fatalf("network-interfaces has %d entries, want 1 (run.sh:424-430)", len(nic))
	}
	net := object(t, nic[0], "network-interfaces[0]")
	if got := net["iface_id"]; got != "eth0" {
		t.Errorf("network-interfaces[0].iface_id = %v, want eth0 (run.sh:426)", got)
	}
	if got := net["host_dev_name"]; got != h.spec.Network.TAP() {
		t.Errorf("network-interfaces[0].host_dev_name = %v, want %q from the attachment", got, h.spec.Network.TAP())
	}
	if got := net["guest_mac"]; got != h.spec.Network.MAC() {
		t.Errorf("network-interfaces[0].guest_mac = %v, want %q from the attachment", got, h.spec.Network.MAC())
	}

	vsock := object(t, cfg["vsock"], "vsock")
	if got := vsock["guest_cid"]; got != float64(3) {
		t.Errorf("vsock.guest_cid = %v, want 3 (run.sh:432)", got)
	}
	if got := vsock["uds_path"]; got != provenUDS {
		t.Errorf("vsock.uds_path = %v, want %q (run.sh:433)", got, provenUDS)
	}

	serial := object(t, cfg["serial"], "serial")
	if got := serial["serial_out_path"]; got != provenSerial {
		t.Errorf("serial.serial_out_path = %v, want %q (run.sh:436)", got, provenSerial)
	}
}

// TestBootStagesTheJail mirrors what run.sh:361-392 puts in the chroot before
// the VMM starts. The config's paths are chroot-relative, so a file that was
// not copied into the jail simply does not exist at boot.
func TestBootStagesTheJail(t *testing.T) {
	h := newHarness(t, nil)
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
	// must be writable (run.sh:390-391).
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
// against run.sh:568-579.
func TestBootPassesTheProvenJailerArgs(t *testing.T) {
	h := newHarness(t, nil)
	if _, err := h.rt.Boot(context.Background(), h.spec); err != nil {
		t.Fatalf("Boot: %v", err)
	}
	argv := h.readArgv(t)

	// "<path>" marks the two slots whose value is configured rather than
	// literal; they are checked separately below.
	want := []string{
		"--id", h.spec.SandboxID, // run.sh:569
		"--exec-file", "<exec>", // run.sh:570
		"--uid", "1000", // run.sh:571
		"--gid", "1000", // run.sh:572
		"--chroot-base-dir", h.rt.Config().ChrootBase, // run.sh:573
		"--netns", "/var/run/netns/netns-sb-1", // run.sh:574
		"--resource-limit", "no-file=4096", // run.sh:575
		"--",                        // run.sh:576
		"--config-file", "/fc.json", // run.sh:577
		"--no-api", // run.sh:578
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

// TestBootDoesNotPartitionTheWritableDrive: the demo boots the raw ext4 as a
// whole block device (run.sh:415). A "p1" suffix or a /dev/ node there would
// silently boot a partition table that does not exist.
func TestBootDoesNotPartitionTheWritableDrive(t *testing.T) {
	h := newHarness(t, nil)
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
		t.Fatalf("drives[1].is_read_only = %v, want false (run.sh:417)", d["is_read_only"])
	}
}
