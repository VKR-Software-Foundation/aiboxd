// Package tests is the black-box suite for internal/shared/image. It imports only the
// image slice's exported API plus internal/shared/kernel, which the slice itself
// depends on, so a test cannot reach past the seam the rest of the tree is
// allowed to use.
package tests

import (
	"errors"
)

// The sentinels are aliases of the slice's own values, not copies: a test that
// matched a local errors.New would prove nothing about what a caller sees.
var (
	ErrInvalidImageRef               = imageErrInvalidImageRef
	ErrImageRefTagAndDigest          = imageErrImageRefTagAndDigest
	ErrInvalidImageConfig            = imageErrInvalidImageConfig
	ErrUserNameNeedsRootfsResolution = imageErrUserNameNeedsRootfsResolution
	ErrUnknownUserGroupPolicy        = kernelErrUnknownUserGroupPolicy
	ErrEmptyCommand                  = imageErrEmptyCommand
)

// errIs is errors.Is, named for the original assertions that spoke in sentinel
// terms.
func errIs(err, target error) bool { return errors.Is(err, target) }
