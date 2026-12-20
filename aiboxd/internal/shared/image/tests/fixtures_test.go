package tests

import (
	"errors"
	"strings"
	"testing"

	"aiboxd/internal/shared/image"
	"aiboxd/internal/shared/kernel"
)

var (
	imageErrInvalidImageRef               = image.ErrInvalidImageRef
	imageErrImageRefTagAndDigest          = image.ErrImageRefTagAndDigest
	imageErrInvalidImageConfig            = image.ErrInvalidImageConfig
	imageErrUserNameNeedsRootfsResolution = image.ErrUserNameNeedsRootfsResolution
	imageErrEmptyCommand                  = image.ErrEmptyCommand
	kernelErrUnknownUserGroupPolicy       = kernel.ErrUnknownUserGroupPolicy
)

// mustRef parses a reference a fixture expects to be valid.
func mustRef(t *testing.T, s string) image.ImageRef {
	t.Helper()
	r, err := image.ParseImageRef(s)
	if err != nil {
		t.Fatalf("ParseImageRef(%q): %v", s, err)
	}
	return r
}

// testDigestHex is a syntactically valid sha256 hex body: 64 lowercase hex
// characters, the length validateDigest requires.
const testDigestHex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// TestImageRefValueEquality pins that the type stays comparable by value, which
// is what lets it be a map key and a struct field compared with ==.
func TestImageRefValueEquality(t *testing.T) {
	a := mustRef(t, "alpine:3.20")
	b := mustRef(t, "alpine:3.20")
	if a != b {
		t.Fatalf("ImageRef is not comparable by value: %+v != %+v", a, b)
	}
}

// TestImageRefSentinelsAreDistinct pins that the two refusal sentinels a caller
// can branch on are different values, and that errors.Is keeps them apart.
func TestImageRefSentinelsAreDistinct(t *testing.T) {
	if errors.Is(image.ErrImageRefTagAndDigest, image.ErrInvalidImageRef) {
		t.Fatal("ErrImageRefTagAndDigest matches ErrInvalidImageRef; a caller cannot tell the two apart")
	}
	if strings.TrimSpace(image.ErrInvalidImageRef.Error()) == "" {
		t.Fatal("ErrInvalidImageRef has an empty message")
	}
}
