// Package artifacts is an outbound adapter slice:
// it implements the ArtifactStore port: image pull, layer ingest, cache and reflink clones.
// It may depend on shared values, domain ports and its own subpackages; the rule is enforced by internal/adapters/outbound/artifacts/tests/imports_test.go.
package artifacts
