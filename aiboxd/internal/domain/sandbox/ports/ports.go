// Package ports declares the driven interfaces the sandbox lifecycle use cases
// reach the host through: Runtime and Machine (microVMs), Network (netns and
// TAP), ArtifactStore (images and writable disks), GuestAgent (the in-guest
// lifecycle channel), IDGenerator, SandboxRepository and the snapshot source a
// create-from-snapshot needs.
//
// It also declares Deps, the wired bundle a use case is constructed against, so
// the ports and the bundle that carries them are one package: a use case that
// grew a port Deps did not know about would otherwise be a field a wiring could
// never satisfy.
//
// The package may import the model and the standard library, and nothing else
// from this module: a port that reached a use case or an adapter would invert
// the dependency the split exists to establish.
//
// The declarations are split by the thing they describe, one file each:
//
//	runtime.go   Runtime, Machine, Diagnoser and BootSpec
//	guest.go     GuestAgent and GuestSpec
//	artifact.go  ArtifactStore and Artifact
//	network.go   Network
//	ids.go       IDGenerator
//	sandbox.go   SandboxCounter, SandboxRepository, MachineRegistry, LockTable,
//	             UserIDs and the snapshot source
//	deps.go      Deps, Validate and ErrMisconfigured
package ports
