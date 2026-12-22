package config

import (
	"aiboxd/internal/adapters/outbound/runtime/firecracker/config"
	"aiboxd/internal/domain/sandbox/ports"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// VMMConfig is the fc.json Firecracker is started with, field for field as
// demo/jailer-net/run.sh writes it (the `cat > "$CFG" <<JSON` heredoc that
// builds fc.json).
//
// Every path in it is CHROOT-RELATIVE: the jailer chroots before exec, so
// Firecracker resolves them inside the jail and a host path here would produce
// "No such file or directory" for a file that plainly exists (run.sh's "WHY
// EVERY PATH LOOKS ODD" note: the chroot is
// <base>/<exec-file-basename>/<id>/root).
type VMMConfig struct {
	BootSource        bootSource    `json:"boot-source"`
	Drives            []drive       `json:"drives"`
	MachineConfig     machineConfig `json:"machine-config"`
	NetworkInterfaces []networkIf   `json:"network-interfaces"`
	Vsock             vsock         `json:"vsock"`
	Serial            serial        `json:"serial"`
}

type bootSource struct {
	KernelImagePath string `json:"kernel_image_path"`
	BootArgs        string `json:"boot_args"`
}

type drive struct {
	DriveID      string `json:"drive_id"`
	PathOnHost   string `json:"path_on_host"`
	IsRootDevice bool   `json:"is_root_device"`
	IsReadOnly   bool   `json:"is_read_only"`
}

type machineConfig struct {
	VCPUCount  int `json:"vcpu_count"`
	MemSizeMiB int `json:"mem_size_mib"`
}

type networkIf struct {
	IfaceID     string `json:"iface_id"`
	HostDevName string `json:"host_dev_name"`
	GuestMAC    string `json:"guest_mac"`
}

type vsock struct {
	GuestCID uint32 `json:"guest_cid"`
	UDSPath  string `json:"uds_path"`
}

type serial struct {
	SerialOutPath string `json:"serial_out_path"`
}

// bootArgs is the demo's boot_args verbatim (run.sh's fc.json `boot_args`). The parts that matter
// to this system: root=/dev/vda ro matches the read-only vda below, rootfstype
// is erofs, and agent.log_vport=1025 is the guest log port.
const bootArgs = "console=ttyS0 root=/dev/vda ro rootfstype=erofs init=/sbin/init " +
	"agent.log_vport=1025 agent.log=debug panic=1"

// BootArgs returns the guest boot_args for goarch. The amd64 argument list is
// the proven demo string unchanged. On arm64 Firecracker's getting-started flow
// prepends keep_bootcon so early boot messages survive before the console
// driver binds; the FDT serial is ns16550a, so console=ttyS0 stays the same.
func BootArgs(goarch string) string {
	if goarch == "arm64" {
		return "keep_bootcon " + bootArgs
	}
	return bootArgs
}

// ifaceID is the demo's iface_id (run.sh's fc.json `iface_id`).
const ifaceID = "eth0"

// Build renders the config for spec.
//
// Two values are deliberately NOT taken from the demo's literals: the TAP name
// and the guest MAC come from spec.Network, because a per-VM TAP is the whole
// point of the attachment and hard-coding tap0 would make every sandbox fight
// over one device. Everything else is the demo's constant.
//
// No "smt" key is written. The brief allows it "if the demo sets it"; the demo
// does not (run.sh's `machine-config`), and its proven boot therefore ran with
// Firecracker's default, so adding the key here would change what was proven.
func Build(spec ports.BootSpec, kernelArg, rootFSArg, writableArg string) VMMConfig {
	drives := []drive{{
		DriveID:      "vda",
		PathOnHost:   rootFSArg,
		IsRootDevice: true,
		IsReadOnly:   true,
	}}
	if spec.WritablePath != "" {
		// The writable drive is the raw ext4 as a whole block device, never a
		// partition of it (run.sh's vdb `drives` entry).
		drives = append(drives, drive{
			DriveID:      "vdb",
			PathOnHost:   writableArg,
			IsRootDevice: false,
			IsReadOnly:   false,
		})
	}
	return VMMConfig{
		BootSource: bootSource{KernelImagePath: kernelArg, BootArgs: BootArgs(runtime.GOARCH)},
		Drives:     drives,
		MachineConfig: machineConfig{
			VCPUCount:  int(spec.VCPUs),
			MemSizeMiB: int(spec.MemoryMiB),
		},
		NetworkInterfaces: []networkIf{{
			IfaceID:     ifaceID,
			HostDevName: spec.Network.TAP(),
			GuestMAC:    spec.Network.MAC(),
		}},
		Vsock:  vsock{GuestCID: config.GuestCID, UDSPath: config.DefaultVsockArg},
		Serial: serial{SerialOutPath: config.ConsoleArg},
	}
}

// Write writes fc.json into the jail root.
func Write(jail string, cfg VMMConfig) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("firecracker: marshal config: %w", err)
	}
	b = append(b, '\n')
	path := filepath.Join(jail, "fc.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return fmt.Errorf("firecracker: write %s: %w", path, err)
	}
	return nil
}
