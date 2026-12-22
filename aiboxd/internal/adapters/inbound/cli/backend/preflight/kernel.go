package preflight

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
)

const (
	// kernelHeaderLen is enough for the DOS header, the ELF header up to
	// e_machine, and the ARM64 Image magic at 0x38.
	kernelHeaderLen = 0x40
	// bzImageHeaderEnd covers the x86 boot signature at 0x1FE and HdrS at 0x202.
	bzImageHeaderEnd = 0x20a

	arm64ImageMagic   = 0x644d5241 // "ARMd" little-endian at offset 0x38
	peMachineARM64    = 0xaa64
	elfMachineX86_64  = 62
	elfMachineAArch64 = 183
)

func resolveArch(arch string) string {
	if arch == "" {
		return runtime.GOARCH
	}
	return arch
}

// checkSupportedArch refuses a host architecture Firecracker does not support
// here. Only amd64 and arm64 are accepted; the refusal names the observed
// architecture and both supported ones.
func checkSupportedArch(arch string) error {
	switch arch {
	case "amd64", "arm64":
		return nil
	default:
		return fmt.Errorf("startup preflight: unsupported host architecture %q: the real backend supports amd64 and arm64", arch)
	}
}

// validateKernel checks that path holds a kernel format Firecracker can boot on
// arch. It reads headers only, never the whole kernel.
func validateKernel(path, arch string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("startup preflight: kernel %s: %w", path, err)
	}
	defer f.Close()
	hdr := make([]byte, bzImageHeaderEnd)
	n, err := io.ReadFull(f, hdr)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return fmt.Errorf("startup preflight: kernel %s: %w", path, err)
	}
	hdr = hdr[:n]
	if n < 4 {
		return tooSmallKernel(path, arch, n)
	}
	switch {
	case isELF(hdr):
		return validateELF(path, arch, hdr)
	case isBzImage(hdr):
		if arch == "amd64" {
			return nil
		}
		return fmt.Errorf("startup preflight: kernel %s: x86_64 bzImage is not bootable on an arm64 host; arm64 Firecracker requires a PE-format ARM64 Image kernel", path)
	case isPE(hdr):
		return validatePE(path, arch, f, hdr)
	default:
		return fmt.Errorf("startup preflight: kernel %s: unrecognised kernel format for a %s host; %s", path, arch, archHint(arch))
	}
}

func tooSmallKernel(path, arch string, n int) error {
	return fmt.Errorf("startup preflight: kernel %s: file too small (%d bytes) to identify a kernel image for a %s host", path, n, arch)
}

func archHint(arch string) string {
	if arch == "arm64" {
		return "arm64 Firecracker requires a PE-format ARM64 Image (arch/arm64/boot/Image)"
	}
	return "amd64 requires an x86_64 bzImage or ELF64 vmlinux"
}

func isELF(h []byte) bool {
	return len(h) >= 4 && h[0] == 0x7f && h[1] == 'E' && h[2] == 'L' && h[3] == 'F'
}

func isPE(h []byte) bool {
	return len(h) >= 2 && h[0] == 'M' && h[1] == 'Z'
}

func isBzImage(h []byte) bool {
	if len(h) < 0x206 {
		return false
	}
	return h[0x1fe] == 0x55 && h[0x1ff] == 0xaa && string(h[0x202:0x206]) == "HdrS"
}

func validateELF(path, arch string, h []byte) error {
	if arch == "arm64" {
		return fmt.Errorf("startup preflight: kernel %s: aarch64 Firecracker requires a PE-format ARM64 Image kernel, not an ELF vmlinux", path)
	}
	if len(h) < 20 {
		return tooSmallKernel(path, arch, len(h))
	}
	if h[4] != 2 {
		return fmt.Errorf("startup preflight: kernel %s: ELF class %d is not an ELF64 x86_64 kernel for an amd64 host", path, h[4])
	}
	machine := binary.LittleEndian.Uint16(h[18:20])
	if machine != elfMachineX86_64 {
		return fmt.Errorf("startup preflight: kernel %s: ELF vmlinux is for %s (machine %d), but this amd64 host requires x86_64 (machine %d)",
			path, elfMachineName(machine), machine, elfMachineX86_64)
	}
	return nil
}

func elfMachineName(machine uint16) string {
	switch machine {
	case elfMachineX86_64:
		return "x86_64"
	case elfMachineAArch64:
		return "aarch64"
	default:
		return "an unsupported architecture"
	}
}

func validatePE(path, arch string, f *os.File, h []byte) error {
	if len(h) < kernelHeaderLen {
		return tooSmallKernel(path, arch, len(h))
	}
	peOff := binary.LittleEndian.Uint32(h[0x3c:0x40])
	if peOff < kernelHeaderLen || peOff > 1<<20 {
		return fmt.Errorf("startup preflight: kernel %s: invalid PE header offset 0x%x for a %s host", path, peOff, arch)
	}
	pe := make([]byte, 6)
	if _, err := f.ReadAt(pe, int64(peOff)); err != nil {
		return fmt.Errorf("startup preflight: kernel %s: PE header at 0x%x is truncated for a %s host: %w", path, peOff, arch, err)
	}
	if string(pe[:4]) != "PE\x00\x00" {
		return fmt.Errorf("startup preflight: kernel %s: MZ image lacks a PE signature for a %s host", path, arch)
	}
	machine := binary.LittleEndian.Uint16(pe[4:6])
	arm64Magic := binary.LittleEndian.Uint32(h[0x38:0x3c]) == arm64ImageMagic
	if arch == "arm64" {
		if machine == peMachineARM64 || arm64Magic {
			return nil
		}
		return fmt.Errorf("startup preflight: kernel %s: PE image is for machine 0x%04x, not ARM64 (0x%04x); arm64 Firecracker requires a PE-format ARM64 Image kernel",
			path, machine, peMachineARM64)
	}
	label := ""
	if machine == peMachineARM64 || arm64Magic {
		label = " ARM64"
	}
	return fmt.Errorf("startup preflight: kernel %s: PE image (machine 0x%04x%s) is not bootable on an amd64 host; x86_64 Firecracker requires a bzImage or ELF64 vmlinux",
		path, machine, label)
}
