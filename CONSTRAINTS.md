# CONSTRAINTS

The gates this repository must never regress on, one section per dimension.
Each names its exact command, the CI job that runs it, and the number measured
on branch `public` at the start of the bounded-context restructure (P0), so a
later phase can prove it did not lower the bar.

**Rule:** a threshold here is the MEASURED baseline, not a target invented on
top of it. Coverage ratchets up only. A dimension whose tool is not wired into
CI is labelled `not gated in CI` rather than being presented as enforced.

All commands run from the repository root unless stated otherwise.

**Tooling note.** The Makefile is being retired in favour of the Go binary,
which is self-contained. This is a two-phase change: Phase 1 (done) replaces the
*install* instructions, which were the ones that actually broke — `make install`
could not run as root on a host with no system-wide `go`, and its relative
operands resolved against root's directory rather than the checkout. Phase 2
adds `aiboxd dev check` / `aiboxd dev conformance` and deletes the Makefile
targets. Until Phase 2 lands, the `make` target names in this document remain
the authoritative way to run the suite, and nothing listed here has been
removed.

---

## 1. Build

**Command:** `cd aiboxd && go build ./...`
**Expected:** exit 0, no output.
**CI job:** none directly — `make test` (job `gates`, step `make test (aiboxd module)`)
cannot compile a package whose non-test files do not build, so a broken build
fails that step. The demo modules are built implicitly by `make test-demo`.

Add both to any manual pre-merge check; CI covers them transitively.

---

## 2. Unit tests

**Command:** `make test` → `cd aiboxd && go test -count=1 ./...`
**Expected:** exit 0; every package `ok` or `no test files`. `-count=1` disables
the test cache so a green run proves the tree passes now.
**CI job:** `gates` → step `make test (aiboxd module)`
(`.gitea/workflows/ci.yml`).

**Demo modules:** `make test-demo` → `go test ./...` in `demo/` and
`demo/agent-probe/` separately, because `go test ./...` in `aiboxd/` cannot
descend into another module.
**CI job:** `gates` → step `make test-demo (demo modules)`
(`.gitea/workflows/ci.yml`).

**Local gates:** `aiboxd dev check` runs `fmt vet test test-demo check-protos
layout-guard cover`; `make check-full` runs those plus `race test-userns`.

---

## 3. Race detector

**Command:** `make race` → `cd aiboxd && CGO_ENABLED=1 go test -count=1 -race ./...`
**Expected:** exit 0.
**Baseline:** exit 0 (P0, `/tmp/opencode/baseline/race.txt`).
**CI job:** `gates` → step `make race` (`.gitea/workflows/ci.yml`). The runner
must provide gcc and CGO; this is documented in the workflow header comment.
`make check-full` runs it locally together with the other gates.

`go test` without `-race` cannot fail on a race, so a green `make test` says
nothing about this dimension.

---

## 4. Conformance

**Command:** `aiboxd dev conformance`
**Expected:** exit 0. Runs the real `@vercel/sandbox` SDK against the built
binary on the fake backend, plus its unit suite.
**CI job:** `gates` → step `make conformance (fake backend, wire gate + unit suite)`
(`.gitea/workflows/ci.yml`). Requires `npm ci` in `conformance/` first
(step `Install conformance dependencies`).

---

## 5. Formatting

**Command:** `make fmt` → `cd aiboxd && gofmt -l .`; fails if the output is non-empty.
**Expected:** exit 0, prints `gofmt clean`.
**CI job:** `gates` → step `make fmt` (`.gitea/workflows/ci.yml`).

`make fmt` covers `aiboxd/` only. The demo modules are not gofmt-gated in CI.

---

## 6. Import boundaries

**Command:** `make vet` → `cd aiboxd && go vet ./...`, and `go vet ./...` in each
demo module.
**Expected:** exit 0.
**Baseline:** exit 0 (P0).
**CI job:** `gates` → step `make vet` (`.gitea/workflows/ci.yml`).

The compile-time half of this dimension — that a package's dependencies are a
DAG with no cycles — is enforced by the build itself (dimension 1). The
direction of each edge is pinned by the architecture tests below, which DO run
in CI as part of `make test`:

| Guard | File | What it pins |
|---|---|---|
| `TestKernelImportsOnlyStdlib` | `aiboxd/internal/shared/kernel/tests/imports_test.go` | `internal/shared/kernel` imports stdlib only, from a CLOSED allow-list |
| `TestImageImportsOnlyStdlibAndKernel` | `aiboxd/internal/shared/image/tests/imports_test.go` | `internal/shared/image` imports stdlib + `internal/shared/kernel` only |
| `TestSandboxImportsOnlyStdlibKernelAndImage` | `aiboxd/internal/domain/sandbox/tests/imports_test.go` | `internal/domain/sandbox` is checked layer by layer: each layer's imports are a closed allow-list of stdlib, `shared/kernel`, `shared/image` and the sibling layers it is allowed to reach, and the root forwards to its layers only |
| `TestDaemonImportsOnlyItsAllowedSlices` | `aiboxd/internal/adapters/inbound/daemon/tests/imports_test.go` | the daemon inbound adapter imports only its allowed slices, with a closed allow-list per production directory including the `handlers` feature subpackages; subpackages never import the slice root |
| `TestSliceRootsStayThin` (and the other layout tests) | `aiboxd/internal/tools/layout/tests/layout_test.go` | repo-wide thin roots, per-file 350-line cap, root tests, banned basenames under `internal/` and `cmd/`, and no subpackage importing its slice root; testkit is test-only: no production file may import a `.../testkit/...` package (`TestLayoutGuardInspectedSlices` subtest) |

**Command (spot check any package):** `cd aiboxd && go list -deps ./internal/shared/kernel`
**Expected:** no `aiboxd/` path except `aiboxd/internal/shared/kernel` itself, and no
import path whose first element contains a dot (i.e. no third-party module).

Baseline: `internal/shared/kernel` depends on stdlib only; `internal/shared/image` on stdlib
plus `internal/shared/kernel` (verified P0+P1 with `go list -deps`).

---

## 7. Test layout

The layout rule the restructure is built on:

- A slice's black-box tests live in `internal/<slice>/tests/` as `package tests`,
  and import the slice's exported API only.
- Naming is by BEHAVIOUR (`image_ref_parse_test.go`, `user_group_policy_test.go`),
  not one file per source file.
- NO `*_test.go` directly in any production directory under `internal/` or
  `cmd/`: every test lives in a sibling `tests/` package. White-box export
  seams are not supported; tests use the exported API, and a legitimate
  exported API may be added when a test genuinely needs it.
  `TestNoRootTestFiles` enforces this repo-wide, and each slice's
  `tests/imports_test.go` rejects root test files in its production
  directories. `export_test.go` and `export_*_test.go` are banned by name and
  must not return.
- Thin slice roots: a library slice root under `internal/` holds at most 4
  production files and 600 production lines (`cmd/` entry points are checked by
  the other rules); no production file under `internal/` or `cmd/` exceeds 350
  lines (generated `*.pb.go` and test-only `tests/` and `testkit/` trees are
  exempt from the 350-line cap). The closed production leaf list in
  `layout_test.go` — `internal/shared/kernel`, `internal/shared/config`,
  `internal/adapters/outbound/fake` (the in-memory backend at 9 files/~1284
  lines), and `internal/tools/resumespike` — is exempt from the thin-root rule
  only, and every entry is checked to be a slice root that exceeds the cap. The
  daemon slice root (`internal/adapters/inbound/daemon`) is a thin root of three
  production files (`doc.go`, `server.go`, `router_routes.go`); its
  dispatcher/route policy lives in the `router` subpackage and its route bodies
  live in `handlers` feature subpackages (`shared`, `sandbox`, `command`,
  `snapshot`, `fs`).
- Banned generic bucket basenames under `internal/` and `cmd/`: `support.go`,
  `support_shared.go`, `*_support.go`, `*_shared.go`, `helpers.go`,
  `*_helpers.go`, `common.go`, `util.go`, `*_util.go`, `shared.go`, `misc.go`,
  `other.go`, `miscellaneous.go`, `*_bodies.go`, `*_paths.go`, non-generated
  `types.go`, `for_tests.go`, `assertions.go`; `doc.go`, `errors.go`,
  `dispatch.go`/`exports.go` (exempt at any depth) and generated `*.pb.go` are
  allowed. `export_test.go` and `export_*_test.go` are banned by name too. The
  one closed content-named exception is
  `internal/adapters/outbound/runtime/kata/payload/payload_guest_paths.go`.
- No subpackage imports its slice root.
- Test-only `testkit/` trees (`adapters/outbound/{artifacts,network}/testkit`)
  are fixtures, never production dependencies; no production file may import a
  `.../testkit/...` package.

**Command:** `cd aiboxd && gofmt -l . && go test ./... -count=1` plus a listing of
the slice roots.

**Expected:**
- `ls aiboxd/internal/shared/kernel/*_test.go` and `ls aiboxd/internal/shared/image/*_test.go`
  both find nothing.
- The `tests` packages pass.

**CI job:** gated by `make test` (`go test -count=1 ./...`) and an explicit
`make layout-guard (repo-wide)` step (`.gitea/workflows/ci.yml`). The
structural half is asserted by
`aiboxd/internal/tools/layout/tests/layout_test.go` — repo-wide checks
`TestSliceRootsStayThin`, `TestNoRootTestFiles`, `TestNoGenericBucketFileNames`,
`TestNoSubpackageImportsItsSliceRoot` and the
`production files do not import testkit` subtest of
`TestLayoutGuardInspectedSlices`, plus the per-file line-cap subtest of
`TestSliceRootsStayThin` — plus each slice's `tests/imports_test.go` and
`tests/layout_test.go` guards. The root-test and banned-name legacy exemption
lists are empty and must stay empty, and the daemon slice root is no longer
thin-root exempt. `*.pb.go` and test-only `testkit/` trees are exempt.
The fake moved from the old `testkit/` tree to `internal/adapters/outbound/fake`.

```
ls aiboxd/internal/shared/kernel/*_test.go aiboxd/internal/shared/image/*_test.go
# expected: "No such file or directory" for each
```

---

## 8. Coverage

**Command:** `make cover`
**Expected:** exit 0; prints `coverage: X% (covered/total statements), floor 82.0%`.
**Floor:** 82.0% (`COVER_FLOOR` in `Makefile`), measured **82.3%**
(9112/11069 statements) on this tree with `go 1.27.5`.
**CI job:** `gates` → step `make cover (aggregate statement coverage floor)`
(`.gitea/workflows/ci.yml`).

`go test -cover ./...` reports 0.0% for every package whose tests live in a
sibling `tests/` package, so `make cover` passes `-coverpkg` over every
production package (`internal/...` and `cmd/...`) and excludes from the
denominator:

- test-only trees: `*/tests`, `*/testkit`, `internal/adapters/inbound/cli/testhelp`;
- the vendored generated kata protocol bindings:
  `internal/adapters/outbound/runtime/kata/protocols/...`.

`cmd/covercheck` merges the duplicate blocks emitted per test binary, prints the
aggregate total, and fails when it drops below `COVER_FLOOR`. The floor ratchets
up only: raise `COVER_FLOOR` and this section together after coverage improves.

Per-slice spot baselines, measured with `-coverpkg` on this tree:

| Slice | Command | Measured |
|---|---|---|
| `internal/shared/kernel` | `cd aiboxd && go test ./internal/shared/kernel/tests/... -coverpkg=./internal/shared/kernel -cover` | 94.7% |
| `internal/shared/image` | `cd aiboxd && go test ./internal/shared/image/tests/... -coverpkg=./internal/shared/image -cover` | 89.0% |

The earlier P0 per-package table named pre-restructure paths (for example
`internal/adapters/artifacts`, `internal/adapters/kata/protocols`,
`internal/domain` and `internal/adapters/httpapi`); those paths moved during the
bounded-context restructure and the table is superseded by the aggregate floor
above. No package may regress below its current measured coverage.

---

## Summary: what CI actually enforces

| Dimension | Command | In CI |
|---|---|---|
| build | `cd aiboxd && go build ./...` | transitively, via `make test` |
| unit | `make test` (`go test -count=1 ./...`) | yes |
| unit (demo) | `make test-demo` | yes |
| race | `make race` | yes (runner needs gcc + CGO) |
| user namespaces | `make test-userns` | yes (runner needs `unshare` + unprivileged userns) |
| conformance | `aiboxd dev conformance` | yes |
| fmt | `make fmt` | yes |
| vet | `make vet` | yes |
| import boundaries | architecture tests (`make test`) | yes |
| test layout | `make layout-guard` (`aiboxd/internal/tools/layout/tests/layout_test.go`) + per-slice `tests/imports_test.go` guards | yes |
| coverage | `make cover` (aggregate floor 82.0%) | yes |
| fast local gate | `aiboxd dev check` (`fmt vet test test-demo check-protos layout-guard cover`) | same gates as CI |
| full local gate | `make check-full` (`fmt vet test test-demo check-protos layout-guard cover race test-userns`) | same gates as CI |
