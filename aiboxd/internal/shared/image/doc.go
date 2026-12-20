// Package image is a shared value slice:
// it holds the image reference and image-config value objects.
// It may depend on the standard library and shared/kernel; the rule is enforced by internal/shared/image/tests/imports_test.go.
// Package image holds the value objects that describe what to boot: a parsed
// OCI image reference and the part of an image's config blob that changes what
// runs inside the container.
//
// It depends on the standard library and internal/shared/kernel, nothing else, and
// internal/shared/image/tests/imports_test.go is what enforces it. The kernel
// dependency is the operator's UserGroupPolicy, which ImageConfig.UserIDs
// takes; the two are separate slices because a reference and an image config
// are separate concepts, and the kernel is below both.
package image
