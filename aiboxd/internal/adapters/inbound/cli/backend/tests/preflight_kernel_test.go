package tests

import (
	"aiboxd/internal/adapters/inbound/cli/backend"
	"aiboxd/internal/adapters/inbound/cli/options"
	"aiboxd/internal/adapters/outbound/host"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	elfMachineX86_64   = 62
	elfMachineAArch64  = 183
	peMachineArm64     = 0xAA64
	peMachineAMD64     = 0x8664
	arm64ImageMagic    = 0x644D5241 // "ARMd" little-endian at offset 0x38
	peHeaderOffset     = 0x40
	peFixtureByteCount = peHeaderOffset + 6
)

func writeKernelFixture(t *testing.T, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatalf("write kernel fixture %s: %v", p, err)
	}
	return p
}

func elfKernelBytes(class byte, machine uint16) []byte {
	b := make([]byte, 64)
	copy(b, []byte{0x7f, 'E', 'L', 'F'})
	b[4] = class
	b[5] = 1 // little-endian
	b[6] = 1 // EV_CURRENT
	binary.LittleEndian.PutUint16(b[18:20], machine)
	return b
}

func bzImageKernelBytes() []byte {
	b := make([]byte, 0x210)
	b[0x1fe] = 0x55
	b[0x1ff] = 0xaa
	copy(b[0x202:0x206], "HdrS")
	return b
}

func peKernelBytes(machine uint16, arm64Magic bool) []byte {
	b := make([]byte, peFixtureByteCount)
	b[0], b[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(b[0x3c:0x40], peHeaderOffset)
	copy(b[peHeaderOffset:peHeaderOffset+4], "PE\x00\x00")
	binary.LittleEndian.PutUint16(b[peHeaderOffset+4:peHeaderOffset+6], machine)
	if arm64Magic {
		binary.LittleEndian.PutUint32(b[0x38:0x3c], arm64ImageMagic)
	}
	return b
}

// amd64KernelPath returns a valid amd64 ELF64 x86-64 kernel fixture for tests
// whose subject is another preflight rule.
func amd64KernelPath(t *testing.T) string {
	t.Helper()
	return writeKernelFixture(t, "vmlinux", elfKernelBytes(2, elfMachineX86_64))
}

func runPreflightWithKernel(t *testing.T, kernelPath, arch string) error {
	t.Helper()
	_, err := backend.Preflight(backend.PreflightOptions{
		Backend:      options.BackendReal,
		Capacity:     0,
		MemMiBPerVM:  256,
		CacheDir:     t.TempDir(),
		Host:         fakeHost(1<<20, 1<<20, host.Thresholds{First: 1, Second: 2, Third: 3}),
		ReflinkProbe: reflinkOK,
		KernelPath:   kernelPath,
		Arch:         arch,
	})
	return err
}

// TestPreflightValidatesKernelFormatForHostArch pins the startup kernel format
// gate: each host architecture accepts the formats Firecracker can boot there
// and refuses a kernel for another architecture or an unidentifiable file.
func TestPreflightValidatesKernelFormatForHostArch(t *testing.T) {
	cases := []struct {
		name    string
		arch    string
		kernel  []byte
		wantErr []string
	}{
		{
			name:   "amd64 ELF64 x86-64 accepted",
			arch:   "amd64",
			kernel: elfKernelBytes(2, elfMachineX86_64),
		},
		{
			name:   "amd64 bzImage accepted",
			arch:   "amd64",
			kernel: bzImageKernelBytes(),
		},
		{
			name:    "amd64 refuses arm64 PE image naming host arch",
			arch:    "amd64",
			kernel:  peKernelBytes(peMachineArm64, true),
			wantErr: []string{"amd64", "x86_64", "ARM64"},
		},
		{
			name:    "amd64 refuses arm64 ELF naming host arch",
			arch:    "amd64",
			kernel:  elfKernelBytes(2, elfMachineAArch64),
			wantErr: []string{"amd64", "x86_64"},
		},
		{
			name:    "amd64 refuses garbage",
			arch:    "amd64",
			kernel:  []byte("not a kernel image at all, just text padding to exceed headers"),
			wantErr: []string{"kernel", "amd64"},
		},
		{
			name:    "amd64 refuses truncated header",
			arch:    "amd64",
			kernel:  []byte{'M', 'Z'},
			wantErr: []string{"kernel", "too small"},
		},
		{
			name:   "arm64 PE ARM64 Image accepted",
			arch:   "arm64",
			kernel: peKernelBytes(peMachineArm64, true),
		},
		{
			name:   "arm64 PE ARM64 Image identified by magic accepted",
			arch:   "arm64",
			kernel: peKernelBytes(0, true),
		},
		{
			name:    "arm64 ELF vmlinux refused with aarch64 guidance",
			arch:    "arm64",
			kernel:  elfKernelBytes(2, elfMachineAArch64),
			wantErr: []string{"aarch64 Firecracker requires a PE-format ARM64 Image kernel, not an ELF vmlinux"},
		},
		{
			name:    "arm64 refuses x86_64 PE image",
			arch:    "arm64",
			kernel:  peKernelBytes(peMachineAMD64, false),
			wantErr: []string{"arm64", "0x8664"},
		},
		{
			name:    "arm64 refuses garbage",
			arch:    "arm64",
			kernel:  []byte("still not a kernel image, just text padding to exceed headers"),
			wantErr: []string{"kernel", "arm64"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kernelPath := writeKernelFixture(t, "kernel", tc.kernel)
			err := runPreflightWithKernel(t, kernelPath, tc.arch)
			if len(tc.wantErr) == 0 {
				if err != nil {
					t.Fatalf("preflight rejected a valid %s kernel: %v", tc.arch, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("preflight accepted an invalid %s kernel (%s)", tc.arch, tc.name)
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not contain %q", err.Error(), want)
				}
			}
		})
	}
}

// TestPreflightRefusesUnsupportedHostArchitecture: only amd64 and arm64 hosts
// are supported by the Firecracker backend; any other GOARCH fails startup with
// the observed and supported architectures named.
func TestPreflightRefusesUnsupportedHostArchitecture(t *testing.T) {
	err := runPreflightWithKernel(t, amd64KernelPath(t), "riscv64")
	if err == nil {
		t.Fatal("preflight accepted an unsupported host architecture riscv64")
	}
	for _, want := range []string{"riscv64", "amd64", "arm64"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not contain %q", err.Error(), want)
		}
	}
}

// TestPreflightRequiresKernelPathForRealBackend: the kernel format check has no
// file to inspect without -kernel, so the real backend refuses instead of
// silently skipping the gate.
func TestPreflightRequiresKernelPathForRealBackend(t *testing.T) {
	_, err := backend.Preflight(backend.PreflightOptions{
		Backend:      options.BackendReal,
		Capacity:     0,
		MemMiBPerVM:  256,
		CacheDir:     t.TempDir(),
		Host:         fakeHost(1<<20, 1<<20, host.Thresholds{First: 1, Second: 2, Third: 3}),
		ReflinkProbe: reflinkOK,
		Arch:         "amd64",
	})
	if err == nil {
		t.Fatal("real backend preflight accepted an empty kernel path")
	}
	if !strings.Contains(err.Error(), "-kernel") {
		t.Errorf("refusal %q does not name -kernel", err.Error())
	}
}

// TestPreflightFakeBackendSkipsKernelAndArchChecks: the fake backend needs no
// kernel file and no host architecture, so unsupported arch and a missing kernel
// path are ignored when Backend is fake.
func TestPreflightFakeBackendSkipsKernelAndArchChecks(t *testing.T) {
	_, err := backend.Preflight(backend.PreflightOptions{
		Backend:      options.BackendFake,
		Capacity:     0,
		MemMiBPerVM:  256,
		CacheDir:     "/does/not/exist",
		Host:         host.Host{},
		ReflinkProbe: func(string) error { t.Error("fake backend ran the reflink probe"); return nil },
		KernelPath:   filepath.Join(t.TempDir(), "missing-kernel"),
		Arch:         "riscv64",
	})
	if err != nil {
		t.Fatalf("fake backend preflight consulted kernel/arch: %v", err)
	}
}
