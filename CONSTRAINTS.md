# CONSTRAINTS

The gates this repository must never regress on, one section per dimension.
Each names its exact command, the CI job that runs it, and the number measured
on branch `public` at the start of the bounded-context restructure (P0), so a
later phase can prove it did not lower the bar.

**Rule:** a threshold here is the MEASURED baseline, not a target invented on
top of it. Coverage ratchets up only. A dimension whose tool is not wired into
CI is labelled `not gated in CI` rather than being presented as enforced.

All commands run from the repository root unless stated otherwise.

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

**Command:** `make test` → `cd aiboxd && go test ./...`
**Expected:** exit 0; every package `ok` or `no test files`.
**CI job:** `gates` → step `make test (aiboxd module)`
(`.gitea/workflows/ci.yml:50-51`).

**Demo modules:** `make test-demo` → `go test ./...` in `demo/` and
`demo/agent-probe/` separately, because `go test ./...` in `aiboxd/` cannot
descend into another module.
**CI job:** `gates` → step `make test-demo (demo modules)`
(`.gitea/workflows/ci.yml:53-54`).

---

## 3. Race detector

**Command:** `make race` → `cd aiboxd && CGO_ENABLED=1 go test -count=1 -race ./...`
**Expected:** exit 0.
**Baseline:** exit 0 (P0, `/tmp/opencode/baseline/race.txt`).
**CI job:** **not gated in CI.** The target exists (`Makefile:379-380`) and needs
CGO plus a race runtime, which the runner image is not guaranteed to provide.
Treat it as a required manual gate before a release; it is not optional by
intent, only unverified automatically.

`go test` without `-race` cannot fail on a race, so a green `make test` says
nothing about this dimension.

---

## 4. Conformance

**Command:** `make conformance`
**Expected:** exit 0. Runs the real `@vercel/sandbox` SDK against the built
binary on the fake backend, plus its unit suite.
**CI job:** `gates` → step `make conformance (fake backend, wire gate + unit suite)`
(`.gitea/workflows/ci.yml:62-63`). Requires `npm ci` in `conformance/` first
(`.gitea/workflows/ci.yml:46-48`).

---

## 5. Formatting

**Command:** `make fmt` → `cd aiboxd && gofmt -l .`; fails if the output is non-empty.
**Expected:** exit 0, prints `gofmt clean`.
**CI job:** `gates` → step `make fmt` (`.gitea/workflows/ci.yml:56-57`).

`make fmt` covers `aiboxd/` only. The demo modules are not gofmt-gated in CI.

---

## 6. Import boundaries

**Command:** `cd aiboxd && go vet ./...`
**Expected:** exit 0.
**Baseline:** exit 0 (P0).
**CI job:** **not gated in CI.** `go vet` is not a step in `.gitea/workflows/ci.yml`;
`make test` runs `go test`, which does not vet. Run it manually before merging.

The compile-time half of this dimension — that a package's dependencies are a
DAG with no cycles — is enforced by the build itself (dimension 1). The
direction of each edge is pinned by the architecture tests below, which DO run
in CI as part of `make test`:

| Guard | File | What it pins |
|---|---|---|
| `TestKernelImportsOnlyStdlib` | `aiboxd/internal/shared/kernel/tests/imports_test.go` | `internal/shared/kernel` imports stdlib only, from a CLOSED allow-list |
| `TestImageImportsOnlyStdlibAndKernel` | `aiboxd/internal/shared/image/tests/imports_test.go` | `internal/shared/image` imports stdlib + `internal/shared/kernel` only |
| `TestSandboxImportsOnlyStdlibKernelAndImage` | `aiboxd/internal/domain/sandbox/tests/imports_test.go` | `internal/domain/sandbox` imports only stdlib, `shared/kernel` and `shared/image` from a closed allow-list |
| `TestDaemonImportsOnlyItsAllowedSlices` | `aiboxd/internal/adapters/inbound/daemon/tests/imports_test.go` | the daemon inbound adapter imports only its allowed slices; subpackages never import the slice root |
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
- NO `*_test.go` directly in `internal/shared/kernel/` or `internal/shared/image/`.
- At most one `export_test.go` per slice, and only if a test genuinely cannot be
  written against the exported API.
- Thin slice roots: a library slice root under `internal/` holds at most 4
  production files and 600 production lines (`cmd/` entry points are checked by
  the other rules); no production file under `internal/` or `cmd/` exceeds 350
  lines (generated `*.pb.go` and test-only `tests/` and `testkit/` trees are
  exempt from the 350-line cap). The closed production leaf list in
  `layout_test.go` — `internal/shared/kernel`, `internal/shared/config`,
  `internal/domain/guestfs`, `internal/adapters/outbound/client`,
  `internal/adapters/outbound/fake` (the in-memory backend at 9 files/~1284
  lines), and `internal/tools/resumespike` — is exempt from the thin-root rule
  only, and every entry is checked to be a slice root that exceeds the cap. The
  daemon slice root (`internal/adapters/inbound/daemon`) remains a closed legacy
  thin-root exemption pending a future production split.
- Banned generic bucket basenames under `internal/` and `cmd/`: `support.go`,
  `support_shared.go`, `*_support.go`, `*_shared.go`, `helpers.go`,
  `*_helpers.go`, `common.go`, `util.go`, `*_util.go`, `shared.go`, `misc.go`,
  `other.go`, `miscellaneous.go`, `*_bodies.go`, `*_paths.go`, non-generated
  `types.go`, `for_tests.go`, `assertions.go`; `doc.go`, `errors.go`,
  `dispatch.go`/`exports.go` (exempt at any depth) and generated `*.pb.go` are
  allowed. The one closed content-named exception is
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

**CI job:** gated by `make test` (`go test ./...`) and an explicit
`layout guard (repo-wide)` step (`.gitea/workflows/ci.yml:65-66`). The
structural half is asserted by
`aiboxd/internal/tools/layout/tests/layout_test.go` — repo-wide checks
`TestSliceRootsStayThin`, `TestNoRootTestFiles`, `TestNoGenericBucketFileNames`,
`TestNoSubpackageImportsItsSliceRoot` and the
`production files do not import testkit` subtest of
`TestLayoutGuardInspectedSlices`, plus the per-file line-cap subtest of
`TestSliceRootsStayThin` — plus each slice's `tests/imports_test.go` and
`tests/layout_test.go` guards. The root-test and banned-name legacy exemption
lists are empty and must stay empty; the daemon slice-root thin-root legacy
exemption remains pending a future production split. `*.pb.go` and test-only
`testkit/` trees are exempt.
The fake moved from the old `testkit/` tree to `internal/adapters/outbound/fake`.

```
ls aiboxd/internal/shared/kernel/*_test.go aiboxd/internal/shared/image/*_test.go
# expected: "No such file or directory" for each
```

---

## 8. Coverage

**Command:** `cd aiboxd && go test ./... -cover`
**Expected:** exit 0. Per-package numbers are the floor.
**CI job:** **not gated in CI.** No coverage threshold is enforced anywhere; this
section records the measured floor so a later change cannot quietly lower it.

### Measured baseline (P0, before the P1 extraction)

The package paths in this table are the P0 homes (except the fake row, which
names its current home), recorded before the bounded-context restructure moved
them into
`internal/adapters/{inbound,outbound}`,
`internal/domain/{sandbox,command,guestfs,snapshot}`,
`internal/shared/{kernel,image,config}`, `internal/composition/wiring`, and
`internal/tools/{layout,resumespike}`. The numbers are the historical floor, not
restated for the new paths.

| Package | Coverage |
|---|---|
| `cmd/aiboxd` | 75.5% |
| `cmd/resume-spike` | 69.1% |
| `internal/adapters/artifacts` | 39.7% |
| `internal/adapters/outbound/fake` | 66.6% (baseline measured at the fake package's old home; code unchanged) |
| `internal/adapters/firecracker` | 74.9% |
| `internal/adapters/httpapi` | 86.1% |
| `internal/adapters/kata` | 82.5% |
| `internal/adapters/kata/protocols` | 0.0% |
| `internal/adapters/kata/protocols/grpc` | 0.0% |
| `internal/adapters/kata/transport` | 83.3% |
| `internal/adapters/network` | 78.3% |
| `internal/app` | 86.8% |
| `internal/assetscmd` | 61.3% |
| `internal/cliui` | 97.7% |
| `internal/daemonclient` | 83.7% |
| `internal/domain` | 92.1% |
| `internal/host` | 67.0% |
| `internal/ports` | `[no statements]` |

### After the P1 extraction

`internal/domain` rises to 96.6% because the value objects it lost were its
least-covered code. The two new slices are measured with `-coverpkg`, since a
black-box `tests` package does not pick up its subject's statements by default:

| Slice | Command | Measured |
|---|---|---|
| `internal/shared/kernel` | `go test ./internal/shared/kernel/tests/... -coverpkg=./internal/shared/kernel -cover` | 90.0% |
| `internal/shared/image` | `go test ./internal/shared/image/tests/... -coverpkg=./internal/shared/image -cover` | 89.0% |

No package's number may fall below its P0 row. `protocols` and `protocols/grpc`
are vendored generated bindings at 0.0%; that is their baseline, not a target to
raise here.

---

## Summary: what CI actually enforces

| Dimension | Command | In CI |
|---|---|---|
| build | `cd aiboxd && go build ./...` | transitively, via `make test` |
| unit | `make test` | yes |
| unit (demo) | `make test-demo` | yes |
| race | `make race` | **no** |
| conformance | `make conformance` | yes |
| fmt | `make fmt` | yes |
| import boundaries | `go vet ./...` + architecture tests | `go vet`: **no**; architecture tests: yes (inside `make test`) |
| test layout | `go test ./...` layout guard (`aiboxd/internal/tools/layout/tests/layout_test.go`) + per-slice `tests/imports_test.go` guards + explicit `layout guard (repo-wide)` step | yes |
| coverage | `go test ./... -cover` | **no** |
