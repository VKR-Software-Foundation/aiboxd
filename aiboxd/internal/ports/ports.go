// Package ports declares the driven (outbound) interfaces the application
// depends on. It contains interfaces and plain data only: no implementation,
// no imports outside the standard library and aiboxd/internal/domain.
//
// The ports are split by responsibility: runtime.go (Runtime, Machine — which
// carries the console, vsock channel and attachment), network.go (Network,
// Attachment), agent.go (Agent), artifact.go (ArtifactStore, Artifact), ids.go
// (IDGenerator). There is deliberately no clock port: no use case reads time,
// and a required dependency nothing calls would misstate the architecture.
//
// Each interface doc comment cites the relevant entry under "Constraints
// inherited from the proven demo" in README.md where a constraint shapes the
// contract. Those constraints are documentation for adapters that do not exist
// yet, not code here.
package ports
