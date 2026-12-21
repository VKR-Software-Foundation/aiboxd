// Package firecracker is an outbound adapter slice:
// it implements sandbox.Runtime with the jailer and Firecracker invocation.
// It may depend on the domain model and ports, shared image and its own subpackages; the rule is enforced by internal/adapters/outbound/runtime/firecracker/tests/imports_test.go.
//
// It implements sandbox.Runtime with the jailer + Firecracker invocation proven
// by demo/jailer-net/run.sh. Every constant and every argument order in this
// package is copied from that script, which produced a real boot (jailer
// confinement, 256 MiB guest, guest→host ICMP, TCP exec). Where a value is not
// obvious the line of the demo that fixes it is cited, because the whole point
// of this adapter is that it starts what the demo started and not what its
// author remembered.
//
// It runs no Firecracker API: the guest's only host surface is the vsock UDS
// under the jail, which is what --no-api exists for (run.sh, the jailer
// invocation's `--config-file /fc.json` / `--no-api` arguments).
//
// THE PACKAGE IS A COMPOSITION. The work lives in six components, each of which
// is readable on its own and imports only config (the leaf) and the slices it
// genuinely shares:
//
//   - config: Config, its construction-time validation, the BootSpec
//     validation, the jail layout helpers and the sentinel errors every
//     component wraps. It launches nothing and reads no /proc.
//   - proc: the shared process, jail-tree and log helpers (liveness, SIGKILL
//     and wait, tree removal, log tails) that boot, process and sweep delegate
//     to.
//   - boot: the launch path — stage the jail, write the VMM config, exec the
//     jailer, take the machine ref from the pid file — and the sandbox.Machine
//     handle it returns.
//   - process: Stop and Diagnose, over a booted machine.
//   - sweep: the startup orphan sweep — the verdict table, the host probes and
//     the ownership proof that licenses a signal.
//   - jail: the confinement check.
//
// The root file (firecracker.go) is the composition: Runtime holds the
// components, and each of its methods forwards. That is the whole reason the subpackages never import this
// package: the direction is config -> proc -> boot/sweep/process/jail -> root.
//
// The exported surface is unchanged: Config, the sentinel errors and
// JailerExitError are re-exported below, so a caller that named them through
// this package keeps compiling.
package firecracker
