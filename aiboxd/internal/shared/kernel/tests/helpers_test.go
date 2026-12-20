// Package tests is the black-box suite for internal/shared/kernel. It imports only the
// kernel's exported API, so a test cannot reach past the seam the rest of the
// tree is allowed to use — which is the point of a slice.
package tests

import (
	"errors"

	"aiboxd/internal/shared/kernel"
)

// The error alias keeps the test bodies reading the same as the originals, which
// asserted errors.Is(err, ErrUnknownUserGroupPolicy) against a package-local
// sentinel. It is a type alias, so it IS the kernel's value: matching it proves
// the caller-visible sentinel, not a test-local copy.
var ErrUnknownUserGroupPolicy = kernel.ErrUnknownUserGroupPolicy

// errIs is errors.Is, named for the same reason: the original assertions spoke
// in sentinel terms and the conversion should not change what they assert.
func errIs(err, target error) bool { return errors.Is(err, target) }
