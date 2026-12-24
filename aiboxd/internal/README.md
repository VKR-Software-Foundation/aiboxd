# aiboxd/internal — hexagon layout

`internal/` follows a ports-and-adapters (hexagon) layout: dependencies point inward.
Inbound adapters (`adapters/inbound`) call the domain; the domain defines the ports
and never imports an adapter; outbound adapters (`adapters/outbound`) implement the
ports. `shared/` holds leaf value objects, `composition/wiring` is the one place that
maps ports to concrete adapters, `testkit/` directories hold test-only fixtures;
`adapters/outbound/fake` is the in-memory backend, and `tools/` holds developer
tools.

```
aiboxd/internal/
  domain/                 # bounded contexts: aggregate, ports, use cases
    command/ guestfs/ sandbox/ session/ snapshot/
  adapters/
    inbound/              # driving side: humans and HTTP
      cli/ daemon/
    outbound/             # driven side: host, VM, guest, disk, network
      artifacts/ client/ fake/ host/ network/ runtime/{firecracker,kata}/
      state/              # the persisted sandbox and session records
      artifacts/testkit/ network/testkit/  # test-only fixtures
  shared/                 # leaf value objects, no project dependencies
    config/ image/ kernel/
  composition/            # the composition root
    wiring/
  tools/                  # developer tools
    covercheck/ devgate/ layout/ resumespike/
```

## Hexagon map

| Layer | Directory | Role | May import |
|---|---|---|---|
| Domain | `domain/{command,guestfs,sandbox,session,snapshot}` | Rules, aggregates, ports and use cases | stdlib, `shared/{kernel,image}`, and `domain/sandbox` (command/session/snapshot only), per-slice allow-lists |
| Inbound adapter | `adapters/inbound/{cli,daemon}` | Drive the domain from the command line or HTTP | `cli`: own subpackages (closed per-directory allow-lists), outbound facades, `shared/{config,kernel}`, domain slices, `composition/wiring`, inbound `daemon`. `daemon`: domain slices, `shared/{image,kernel}` as needed, own subpackages (`dto`, `httpx`, `views`, `handlers`, and `handlers/{shared,sandbox,command,snapshot,fs}`); never wiring, outbound, fake, or testkit |
| Outbound adapter | `adapters/outbound/{artifacts,client,fake,host,network,runtime/*}` | Implement domain ports against the host, VM, guest, disk and network; `fake` is the in-memory backend | domain model/ports, `shared/*`, its own subpackages; `client` is stdlib-only |
| Shared value | `shared/{config,image,kernel}` | Leaf value objects every slice needs | stdlib; `image` may also import `shared/kernel` |
| Composition | `composition/wiring` | The one place that maps ports to concrete adapters | stdlib, outbound adapters (`artifacts`, `fake`, `network`, `runtime/{firecracker,kata}`), domain (`command`, `sandbox`, `snapshot`), `shared/kernel` |
| Test-only fixtures | `*/testkit/` (`adapters/outbound/{artifacts,network}/testkit`) | Test doubles for tests | never imported by production files (repo-wide guard) |
| Tool | `tools/resumespike` | Standalone preserved-disk resume gate | stdlib, domain `{command,guestfs,sandbox}`, `shared/{image,kernel}`, outbound `artifacts`/`host`, `composition/wiring` |

## The through-line: one HTTP request → a running microVM

1. `adapters/inbound/daemon` registers routes in `router_routes.go`; each route
   binds a method in `handlers` (`bind.go`), which delegates to a feature
   package (`handlers/{sandbox,command,snapshot,fs}`) over `handlers/shared`,
   with wire bodies in `dto` and per-sandbox wire state in `views`.
2. A create handler calls the domain facade `domain/sandbox` (`facade.go`):
   `NewCreateSandbox(deps)` returns a `*CreateSandbox`; its `CreateSandbox` method
   (`domain/sandbox/usecase/create.go`) is the use case.
3. The use case talks only to the ports declared in `domain/sandbox/ports`:
   `Deps`, `Runtime`, `Network`, `ArtifactStore` and `GuestAgent`.
4. The concrete implementations live under `adapters/outbound/`:
   `runtime/firecracker` (VM boot), `runtime/kata` (guest agent), `network`
   (netns + TAP), and `artifacts` (image pull, ingest, cache, reflink clone).
5. `composition/wiring` constructs those adapters and the shared handle/lock tables
   (`RealAdapters`, `NewSharedState`, `Deps`, `CommandDeps`, `SnapshotDeps`).
6. CLI verbs in `adapters/inbound/cli` reach a running daemon through
   `adapters/outbound/client`.

## Where to look first

| Question | Start here |
|---|---|
| Domain rules, state machine, use cases | `domain/sandbox/{model,usecase}`; `domain/{command,guestfs,snapshot}` |
| HTTP routes, request/response shapes | `adapters/inbound/daemon` |
| CLI commands, flags, options, install | `adapters/inbound/cli` |
| VM boot, jail, Firecracker process | `adapters/outbound/runtime/firecracker` |
| Guest agent, vsock transport, protocols | `adapters/outbound/runtime/kata` |
| Networking, egress, firewall | `adapters/outbound/network` |
| Images, artifacts, snapshots on disk | `adapters/outbound/artifacts` |
| Host assets, prerequisites, install | `adapters/outbound/host` |

## Rules and guards

- Slices have closed allow-list guards in their `tests/imports_test.go` (the CLI
  and daemon guards cover their subpackages per directory); a new dependency is
  a deliberate entry there.
- The repo-wide layout guard is
  `internal/tools/layout/tests/layout_test.go` (thin slice roots, no root test
  files, banned generic basenames, no subpackage importing its slice root).
  Its `TestLayoutGuardInspectedSlices` / `production files do not import testkit`
  subtest enforces that testkit is test-only. The root-test and banned-name
  legacy exemption lists are empty, and the daemon slice root is a thin root
  (three production files) whose dispatcher/route policy lives in `router` and
  whose route bodies live in `handlers` feature subpackages.
- `CONSTRAINTS.md` records the gates and their measured baselines; `make test` runs
  them in CI.
- Generated bindings (`*.pb.go`) are exempt from the hand-written dependency rule;
  the kata protocols live at `adapters/outbound/runtime/kata/protocols` and are
  checked by `make check-protos`.
- Closed leaf exemptions from the thin-root rule: `shared/kernel`,
  `shared/config`, `adapters/outbound/fake`, and `tools/resumespike` (each is
  checked to be a slice root that exceeds the cap). The daemon slice root
  (`adapters/inbound/daemon`) is a thin root of three production files, with
  its dispatcher/route policy in `router` and its route bodies in
  `handlers/{shared,sandbox,command,snapshot,fs}`.
