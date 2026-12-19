package domain

import (
	"errors"
	"strings"
	"testing"
)

// TestValidateIDArefusesDotDotDot pins the two names that pass the alphabet but
// are not names at all: "." resolves to a directory itself and ".." to its
// parent, so an id that spelled them would make every path built from it point
// somewhere else. The artifacts store and the firecracker jail each refuse them
// on their own; the domain must refuse them first, before a side effect.
func TestValidateIDArefusesDotDotDot(t *testing.T) {
	for _, id := range []string{".", ".."} {
		err := ValidateSandboxID(id)
		if !errors.Is(err, ErrInvalidID) {
			t.Errorf("ValidateSandboxID(%q) = %v, want ErrInvalidID: a path-relative name is not an id", id, err)
		}
	}
	// A dot INSIDE a name is ordinary and stays accepted.
	for _, id := range []string{"a.b", ".hidden-looking", "sb.1"} {
		if err := ValidateSandboxID(id); err != nil {
			t.Errorf("ValidateSandboxID(%q) = %v, want nil", id, err)
		}
	}
}

// TestValidateIDHasALengthBound: an id becomes a directory name, a jail
// directory, a netns name and a TAP name. Unbounded it overruns the kernel's
// interface-name limit and every fixed buffer on the way down, so the domain
// bounds it once, here, where the adapter's copy cannot disagree.
func TestValidateIDHasALengthBound(t *testing.T) {
	if MaxSandboxIDLen != 32 {
		t.Fatalf("MaxSandboxIDLen = %d, want 32: past that the network adapter's fitName has to "+
			"truncate before the human-readable part ends, and `ip netns list` stops naming the "+
			"sandbox", MaxSandboxIDLen)
	}
	atLimit := strings.Repeat("a", MaxSandboxIDLen)
	if err := ValidateSandboxID(atLimit); err != nil {
		t.Fatalf("ValidateSandboxID(%d chars) = %v, want nil", MaxSandboxIDLen, err)
	}
	overLimit := strings.Repeat("a", MaxSandboxIDLen+1)
	err := ValidateSandboxID(overLimit)
	if !errors.Is(err, ErrInvalidID) {
		t.Fatalf("ValidateSandboxID(%d chars) = %v, want ErrInvalidID", MaxSandboxIDLen+1, err)
	}
	if !strings.Contains(err.Error(), "32") {
		t.Errorf("the refusal %q does not state the limit a client has to satisfy", err)
	}
}

// TestNewSandboxRefusesARejectedName keeps the constructor aligned with the
// standalone validator: a name the validator refuses can never describe an
// aggregate either.
func TestNewSandboxRefusesARejectedName(t *testing.T) {
	img, err := ParseImageRef("alpine:3.20")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := NewMemoryMiB(MinMemoryMiB)
	if err != nil {
		t.Fatal(err)
	}
	vcpu, err := NewVCPUs(1)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"..", strings.Repeat("z", MaxSandboxIDLen+1)} {
		if _, err := NewSandbox(id, img, mem, vcpu); !errors.Is(err, ErrInvalidID) {
			t.Errorf("NewSandbox(%q) = %v, want ErrInvalidID", id, err)
		}
	}
}
