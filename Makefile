# One-command gates for aiboxd.
#
# `aiboxd dev conformance` is the interesting command: it runs the real,
# unmodified @vercel/sandbox SDK against the real aiboxd binary. The SDK's zod
# validators are the oracle; nothing here transcribes their schema.
#
# The `check` and `conformance` targets have moved to the binary as
# `aiboxd dev check` and `aiboxd dev conformance`; the individual targets remain.

SHELL := /usr/bin/bash
.DEFAULT_GOAL := help
.NOTPARALLEL := 1

GO      ?= go
NODE    ?= node
NPM     ?= npm
GOFMT   ?= gofmt
UNSHARE ?= unshare
AIBOXD_DIR := aiboxd
CONFORMANCE_DIR := conformance
# Minimum Node version: the engines.node floor of @vercel/sandbox 5.4.1
# (conformance/node_modules/@vercel/sandbox/package.json). Checked at runtime.
NODE_MIN := 22.19.0

# The release version reported by `aiboxd version`. It lives in ONE file, which
# the Go binary embeds (versioncmd/version.go), so a plain `go build` of
# cmd/aiboxd already reports it: there is no -ldflags injection and nothing to
# keep in sync. `make bump VERSION=x.y.z` writes the file; every consumer below
# reads it back from the same path.
VERSION_FILE := $(AIBOXD_DIR)/internal/adapters/inbound/cli/versioncmd/VERSION
VERSION := $(strip $(file <$(VERSION_FILE)))

# A MISSING OR EMPTY VERSION FILE IS A PARSE-TIME ERROR, not an empty version
# that builds silently and makes `aiboxd version` print "aiboxd ". The test is on
# the file's word count rather than on $(VERSION), because command-line VERSION=
# wins over any assignment here: `make bump VERSION=x.y.z` must still parse when
# the file is exactly what it is about to create.
VERSION_FILE_WORDS := $(words $(file <$(VERSION_FILE)))
ifeq ($(VERSION_FILE_WORDS),0)
ifneq ($(origin VERSION),command line)
$(error release version file $(VERSION_FILE) is missing or empty; run `make bump VERSION=x.y.z`)
endif
endif

# SEMVER_CHECK is the shape of the release version: digits.digits.digits, nothing
# else. It is a shell script, run by $(SHELL) and given the value as $1, that
# exits 0 for a well-formed value and 1 for anything else.
#
# WHY PARAMETER EXPANSION AND NOT A `case` GLOB. The pattern this replaces was
# `[0-9]*.[0-9]*.[0-9]*`, and in a shell glob the `*` after a character class
# matches ANYTHING, not "the previous class, repeated": so 1.2.3.4 passed, 1.2.3abc
# passed, and 1.2 instead of 1.2.3 passed. A glob cannot express "one or more
# digits" for the same reason — `[0-9][0-9]*` happens to accept one digit and
# then anything, so it reads as correct and is not. So the checks are structural:
# exactly two dots, no empty group (`.`, `..`), then each of the three groups
# must be non-empty and contain only digits. ${v%%.*} and ${rest#*.} split on the
# FIRST dot, which is what makes the three groups addressable at all.
#
# The body is written with $$ so make leaves the shell's $ alone for the shell to
# expand; '$(call SEMVER_CHECK)' is the intended call.
define SEMVER_CHECK
v=$${1-}; is_digits() { case $${1-} in ""|*[!0123456789]*) return 1;; esac; return 0; }; case $$v in *.*.*.*|.*|*.|*..*) exit 1;; esac; case $$v in *.*.*) ;; *) exit 1;; esac; a=$${v%%.*}; rest=$${v#*.}; b=$${rest%%.*}; c=$${rest#*.}; { is_digits "$$a" && is_digits "$$b" && is_digits "$$c"; } || exit 1
endef

# Free port picked by node binding :0 and reporting the assignment. The server
# and the driver both read this one value, so a conflict cannot silently pass.
pick-port = $(shell $(NODE) -e 'const s=require("node:net").createServer();s.listen(0,"127.0.0.1",()=>{process.stdout.write(String(s.address().port));s.close()})')

.PHONY: help bump build conformance conformance-deps conformance-guest conformance-fs check test test-demo check-protos vet layout-guard cover check-full race test-userns fmt resume-spike agent-demo multi-api stdin-probe assets assets-status assets-verify assets-clean assets-clean-all sdk-latest install uninstall uninstall-purge

help: ## List the targets.
	@printf '%-19s %s\n' \
	  'help'          'List the targets.' \
	  'bump'          'Write VERSION=x.y.z into $(VERSION_FILE), the one source of the release version.' \
	  'build'         'Build aiboxd with a plain `go build`; the version is embedded, so no flags are needed.' \
	  'conformance-deps' 'Check Node and install the @vercel/sandbox deps if they are missing (shared prerequisite).' \
	  'conformance-guest' 'Prove a REAL guest answered (needs AIBOXD_URL, AIBOXD_AUTH_TOKEN, -backend=real; auto-installs Node deps if missing).' \
	  'conformance-fs' 'Prove fs/write, fs/read and fs/mkdir on a REAL guest (needs AIBOXD_URL, AIBOXD_AUTH_TOKEN, -backend=real; auto-installs Node deps if missing).' \
	  'agent-demo'    'Run the LLM tool loop against a REAL aiboxd (AIBOXD_URL, AIBOXD_AUTH_TOKEN, OPENAI_API_KEY, OPENAI_MODEL; SCENARIO=lorem|uname).' \
	  'multi-api'     'Run the fetch/write/read harness against a REAL aiboxd (add NO_MODEL=1 for tools-only; OPENAI_BASE_URL, OPENAI_API_KEY, OPENAI_MODEL, PROBE_URL).' \
	  'stdin-probe'   'Measure the stdin route against a REAL aiboxd (AIBOXD_URL, AIBOXD_AUTH_TOKEN).' \
	  'test'          'go test -count=1 ./... in aiboxd.' \
	  'test-demo'     'go test ./... in the demo modules (demo/, demo/agent-probe/).' \
	  'check-protos'  'Detect drift between the two vendored kata protocol trees (read-only).' \
	  'vet'           'go vet ./... in aiboxd and the demo modules.' \
	  'layout-guard'  'Run the repo-wide layout guard tests (internal/tools/layout/tests).' \
	  'cover'         'Aggregate statement coverage over production packages, failing below COVER_FLOOR.' \
	  'check-full'    'Run every gate: the fast steps plus race and test-userns (needs CGO and unprivileged user namespaces).' \
	  'race'          'go test -race ./... across every package (needs CGO).' \
	  'test-userns'   'go test ./... in aiboxd inside `unshare -r` (see target comment).' \
	  'fmt'           'Fail if anything under aiboxd or the demo modules is not gofmt-formatted.' \
	  'resume-spike'  'Build cmd/resume-spike, the preserved-disk resume proof (builds only; a real run needs root, KVM and assets).' \
	  'assets'        'Fetch + checksum-verify the -backend=real VM assets (assets/ is gitignored; see target comment).' \
	  'assets-status' 'Report each VM asset as present/absent and hash-match/mismatch (exit non-zero if unusable).' \
	  'assets-verify' 'Hash-check the VM assets offline; no network, no writes.' \
	  'assets-clean'  'Remove what fetch produced, keeping the downloaded archives (offline re-fetch); assets clean -all drops them too.' \
	  'assets-clean-all' 'Remove what fetch produced AND the downloaded archives: the next fetch needs network.' \
	  'sdk-latest'    'Report the pinned @vercel/sandbox version, the lockfile-resolved version and the registry latest (network; always exits 0).' \
	  'install'       'Install the binary, unit, config example and assets (PREFIX=/usr/local, DESTDIR=, ASSETS_PREFIX=/usr/share/aiboxd/assets).' \
	  'uninstall'     'Remove exactly the files `install` wrote (same PREFIX/DESTDIR/ASSETS_PREFIX); keeps config.toml, state and log.' \
	  'uninstall-purge' 'uninstall plus config.toml, the daemon state directory (/var/lib/aiboxd) and its log (/var/log/aiboxd.log).'

# bump is the ONLY supported way to move the release version, and it moves it in
# one place: $(VERSION_FILE). The Go binary embeds that file, the Makefile reads
# it back into $(VERSION), debian/rules and the PKGBUILD read it from their own
# trees, and the README badge reports whatever tag GitHub publishes — so a bump
# command, not a checklist, is what keeps them from drifting.
#
# The value is validated before anything is written: a missing argument is a
# usage error and a malformed one is a shape error, never a rewritten VERSION
# file. The presence check is on $(origin VERSION), not on $(VERSION) being
# non-empty: VERSION is already populated by the $(file <...) read, so `make
# bump` with no argument would otherwise "bump" to the value it just read and
# exit 0, reporting success while doing nothing. The SHAPE check is SEMVER_CHECK
# (below): digits.digits.digits and nothing else.
#
# packaging/debian/changelog is deliberately NOT rewritten here. It is release
# history: the entry records when a version existed, and
# TestPackagingVersionsStayInSync fails until the new one has an entry, which is
# the prompt for the maintainer to write one. A machine-generated changelog is
# how release notes become a lie.
bump: ## Write VERSION=x.y.z into the VERSION file (the one source of the release version).
	$(if $(filter command line,$(origin VERSION)),,$(error usage: make bump VERSION=x.y.z))
	@$(SHELL) -c '$(call SEMVER_CHECK)' sh "$(VERSION)" || { \
	  echo "FAILED: VERSION=$(VERSION) is not x.y.z (digits, two dots, nothing else)" >&2; \
	  exit 1; \
	}
	printf '%s\n' "$(VERSION)" > $(VERSION_FILE)
	@echo "version $(VERSION) written to $(VERSION_FILE); add a packaging/debian/changelog entry before tagging"

build: ## Build cmd/aiboxd with a plain `go build` (the version is embedded).
	cd $(AIBOXD_DIR) && $(GO) build -o aiboxd ./cmd/aiboxd

# The retired `conformance` target refuses instead of resolving to nothing. A
# directory named conformance/ exists at the top level, so without this rule
# `make conformance` would match that directory and report "Nothing to be done"
# with exit status 0 -- a silent success that tests nothing, which is worse than
# a missing target because a script or a habit keeps its green tick.
conformance:
	@echo "FAILED: the conformance target is retired; run \`aiboxd dev conformance\` instead" >&2
	@exit 2

# Shared prerequisite for every target that imports @vercel/sandbox. It checks
# Node >= NODE_MIN and, only when @vercel/sandbox does not resolve from
# conformance/, installs conformance/node_modules with `npm ci`. When deps are
# already installed it is silent, offline and never invokes npm. It never
# builds or starts a server.
conformance-deps:
	@set -e; \
	if ! command -v $(NODE) >/dev/null 2>&1; then \
	  echo "FAILED: '$(NODE)' not found; conformance requires Node >=$(NODE_MIN) (see conformance/README.md)" >&2; \
	  exit 1; \
	fi; \
	if ! $(NODE) -e 'const [a,b,c]=process.versions.node.split(".").map(Number); const [x,y,z]=process.argv[1].split(".").map(Number); process.exit(a>x||(a===x&&(b>y||(b===y&&c>=z)))?0:1)' $(NODE_MIN); then \
	  echo "FAILED: conformance requires Node >=$(NODE_MIN), found $$($(NODE) --version) (see conformance/README.md)" >&2; \
	  exit 1; \
	fi; \
	if ! ( cd $(CONFORMANCE_DIR) && $(NODE) --input-type=module -e 'import("@vercel/sandbox").catch(()=>process.exit(1))' ); then \
	  if ! command -v $(NPM) >/dev/null 2>&1; then \
	    echo "FAILED: '$(NPM)' not found; it is needed to install $(CONFORMANCE_DIR)/node_modules (see conformance/README.md)" >&2; \
	    exit 1; \
	  fi; \
	  echo "installing $(CONFORMANCE_DIR) dependencies (npm ci)"; \
	  if ! ( cd $(CONFORMANCE_DIR) && $(NPM) ci --no-audit --no-fund ); then \
	    echo "FAILED: npm ci in $(CONFORMANCE_DIR) failed; check network/registry access, then run 'cd $(CONFORMANCE_DIR) && npm ci' manually (see conformance/README.md)" >&2; \
	    exit 1; \
	  fi; \
	fi

# Build to a temp path, start it on an ephemeral 127.0.0.1 port, poll until
# GET /v2/sandboxes answers, run the live driver, and kill the server on every
# exit path. Exit status is the driver's.
#
# Self-bootstrapping: the conformance-deps prerequisite checks Node >=
# $(NODE_MIN) and runs `npm ci --no-audit --no-fund` in conformance/ only if
# @vercel/sandbox does not resolve there. With deps present the run is offline.
# The readiness probe uses $(NODE) (no curl), and the loop uses bash brace
# expansion (no seq); the recipe needs bash plus coreutils mktemp/sleep/rm.
#
# The poll is bounded by a COUNT, not a deadline (150 iterations), and each
# iteration waits 0.1s between probes. So the bound is "no more than ~15s",
# and there IS a sleep in the loop: it is the retry pacing, not a fixed wait
# before the first probe. The first probe runs immediately, so a daemon that
# is already listening is never delayed by it.
#
# The daemon now REQUIRES a shared bearer token (-auth-token, or
# AIBOXD_AUTH_TOKEN) and refuses to start without one, so this target supplies
# one and hands the SAME value to both sides: the daemon that checks it and the
# SDK driver that presents it. The readiness probe sends it too — an
# unauthenticated probe would get the new 401 and the target would time out.
# The value is a throwaway literal, not a secret: it only ever protects a
# 127.0.0.1 listener that lives for the length of this run.
#
# It also supplies -dns. The daemon refuses to start when neither -dns nor
# AIBOXD_DNS is given AND the host's resolv.conf names nothing a sandbox
# network namespace can reach — which is the normal case on a
# systemd-resolved host, whose resolv.conf holds only the 127.0.0.53 stub.
# The fake backend never resolves anything, so the value only has to be a
# well-formed upstream address rather than one of this host's; a literal from
# TEST-NET-1 documents that. The conformance run therefore exercises the flag
# it now documents, instead of depending on the operator's /etc/resolv.conf.
#
# THE SETTINGS AND THE LOG GO THROUGH THE DAEMON, NOT THE SHELL. Everything the
# daemon used to receive as a pile of flags is written into a config.toml in the
# temp dir, and the daemon is started as `aiboxd -config <tmp>/config.toml run`.
# Its startup report — and everything the API logs — goes to the `[log] file` the
# same config names, so there is no `>"$$log" 2>&1` here: the daemon writes its own
# log, and the shell starts it in the background with `&` and its inherited
# terminal. That is the whole of what a service unit does, and this target is the
# proof the two agree.
dns_servers = 192.0.2.53

# `conformance` (now `aiboxd dev conformance`) proves the SDK and the HTTP
# surface agree, and it must keep doing that against the fake backend. It cannot
# prove a guest ran: its two
# behavioural assertions (stdout "hello\n", exit 7) are exactly the scripted
# fake's output (internal/composition/wiring/wiring.go NewScriptedStreamer), so the fake passes
# them. This target is the missing half, and it is a separate suite on purpose —
# adding a guest assertion to live.mjs would either break the fake gate or force
# the fake to imitate a guest.
#
# It does not start or build a server: the operator runs `aiboxd
# -config <path> run` (privileged, with assets) and points AIBOXD_URL at it, the
# same contract as agent-demo. There is no self-contained variant to provide,
# and no fake backend can satisfy it. The shared conformance-deps preflight is
# invoked only AFTER the AIBOXD_URL/AIBOXD_AUTH_TOKEN checks, so a missing env
# fails fast before any Node/npm check or npm ci; it never starts a daemon.
#
# AIBOXD_AUTH_TOKEN is FORWARDED, never defaulted: the daemon already has a
# token and this target cannot know it, so inventing one here would present a
# credential the server was never started with. One variable covers all three
# tools (conformance, conformance-guest, agent-demo).
conformance-guest: ## Prove a REAL guest answered (needs AIBOXD_URL and -backend=real).
	@test -n "$$AIBOXD_URL" || { \
	  echo "FAILED: set AIBOXD_URL to an aiboxd running -backend=real" >&2; \
	  exit 1; \
	}
	@test -n "$$AIBOXD_AUTH_TOKEN" || { \
	  echo "FAILED: set AIBOXD_AUTH_TOKEN to the token that aiboxd was started with" >&2; \
	  exit 1; \
	}
	+@$(MAKE) --no-print-directory conformance-deps
	cd $(CONFORMANCE_DIR) && AIBOXD_AUTH_TOKEN="$$AIBOXD_AUTH_TOKEN" $(NODE) guest.mjs

# The filesystem-route gate: Sandbox.fs.writeFile, fs.readFile and fs.mkdir on
# a REAL guest, with every result checked by a guest runCommand. Like
# conformance-guest it needs AIBOXD_URL pointing at aiboxd -backend=real, and
# AIBOXD_AUTH_TOKEN is forwarded, never defaulted. Like conformance-guest it
# runs the conformance-deps preflight only after both env checks pass.
conformance-fs: ## Prove fs/write, fs/read and fs/mkdir on a REAL guest (needs AIBOXD_URL, AIBOXD_AUTH_TOKEN, -backend=real).
	@test -n "$$AIBOXD_URL" || { \
	  echo "FAILED: set AIBOXD_URL to an aiboxd running -backend=real" >&2; \
	  exit 1; \
	}
	@test -n "$$AIBOXD_AUTH_TOKEN" || { \
	  echo "FAILED: set AIBOXD_AUTH_TOKEN to the token that aiboxd was started with" >&2; \
	  exit 1; \
	}
	+@$(MAKE) --no-print-directory conformance-deps
	cd $(CONFORMANCE_DIR) && AIBOXD_AUTH_TOKEN="$$AIBOXD_AUTH_TOKEN" $(NODE) fs-write.mjs

# ---------------------------------------------------------------------------
# sdk-latest — "am I on the latest?" for the @vercel/sandbox pin
# ---------------------------------------------------------------------------
#
# The pin is EXACT (`5.4.1`), not a range, so the only thing that picks a build
# is conformance/package.json itself — and the lockfile must agree with it:
# `npm ci` in conformance/ installs exactly what
# conformance/package-lock.json resolved, and `make conformance` therefore runs
# the version both files name (its conformance-deps prerequisite runs `npm ci`
# when deps are missing). "Am I on the latest?" is still a question about
# two different things — the DECLARED pin (what we ask for) and the LOCK (what we
# actually install) — so this target prints both, plus
# the registry's current `dist-tags.latest`, and says which case it is.
#
# IT NEVER FAILS A BUILD. Every outcome here is informational: behind, up to
# date, a missing lock entry, or no network at all. All of them exit 0, because
# a target that goes red for being behind turns a notification into a broken
# build, and the interesting signal (a release that changed the wire format) is
# `make conformance`, not this.
#
# NO NEW DEPENDENCY. The request goes through $(NODE), which the Makefile
# already uses for exactly this kind of inline probe (pick-port, above), so
# nothing here needs curl or jq. $${HTTPS_PROXY} is honoured by Node's fetch,
# which is how the offline case is exercised. AbortSignal.timeout bounds the
# request so a black-holed network cannot hang the target: no timeout means the
# operator's Ctrl-C is the only exit.
#
# It reads files rather than shelling out to `node -p require(...)` per field:
# one $(NODE) invocation prints the whole report, so the three sources cannot
# be observed at different moments.
#
# This target touches the network only when invoked. `test` never does.
# `conformance` (and its guest/fs siblings) stay offline once
# conformance/node_modules is installed; only a missing-deps run calls `npm ci`.
# The pin's reporting half lives in the binary (`aiboxd sdk latest`), so this
# target is a wrapper: an operator with aiboxd and no node gets the same answer.
# It reads conformance/package.json (the exact pin), package-lock.json (what npm ci
# installs) and the registry's dist-tags.latest, and exits 0 in every informational
# case -- behind, offline, timeout -- because it reports rather than judges.
SDK_PKG := $(CONFORMANCE_DIR)/package.json
SDK_LOCK := $(CONFORMANCE_DIR)/package-lock.json

sdk-latest: ## Report the pinned SDK version, the lockfile-resolved version and registry latest.
	cd $(AIBOXD_DIR) && $(GO) run ./cmd/aiboxd sdk latest -dir "$(abspath $(CONFORMANCE_DIR))"

test: ## go test -count=1 ./... in aiboxd.
	cd $(AIBOXD_DIR) && $(GO) test -count=1 ./...

# The demo tree has its OWN two Go modules — demo/go.mod and
# demo/agent-probe/go.mod — which `make test` cannot reach: `go test ./...` in
# aiboxd/ cannot descend into a separate module. That is why the demo script's
# contract tests (demo/agent-probe/contract_script_test.go, which pin the exact
# strings run.sh greps) and the manifest/overlay tests were not gated by any
# target before this one. Each module is run from its own directory because
# that is where its go.mod is; there is no `-C` flag to paper over it.
#
# Both modules declare `go 1.26.0` while aiboxd/go.mod declares 1.27.5, so the
# toolchain that runs this must satisfy the LOWER of the two: a 1.27.5
# toolchain does, and GOTOOLCHAIN=auto lets an older one fetch the right one.
DEMO_DIRS := demo demo/agent-probe

test-demo: ## go test ./... in the demo modules (demo/, demo/agent-probe/).
	@set -e; \
	for d in $(DEMO_DIRS); do \
	  echo "go test ./... in $$d"; \
	  ( cd "$$d" && $(GO) test ./... ); \
	done

# check-protos fails when the two vendored copies of the kata gRPC bindings
# drift apart. They are two copies of the SAME generated code in two modules
# (aiboxd/internal/adapters/outbound/runtime/kata/protocols and
# demo/agent-probe/internal/kata/protocols), so the agent the daemon speaks to
# and the one the probe speaks to are only guaranteed compatible while the
# files agree.
#
# The files are GENERATED and are NOT edited by this target: it only reads.
# Regenerate from the kata-containers release instead of hand-editing either
# copy.
#
# The comparison is NOT a bare `diff -r`. Two differences are structural and
# expected, so neither is drift:
#   * each module imports its OWN protocols package, so the import line differs
#     (aiboxd/internal/adapters/outbound/runtime/kata/protocols vs
#     kata-agent-probe/internal/kata/protocols);
#   * two files exist in only one module: protocols/doc.go (aiboxd's package
#     doc) and grpc/utils.go (the probe's helper).
# Everything else must be byte-identical, so any change to a .pb.go that is not
# one of those is caught. -I excludes by regex and -x by basename.
PROTO_AI := aiboxd/internal/adapters/outbound/runtime/kata/protocols
PROTO_DEMO := demo/agent-probe/internal/kata/protocols

check-protos: ## Detect drift between the two vendored kata protocol trees (read-only).
	@out=$$(diff -r \
	  -I 'protocols "aiboxd/internal/adapters/outbound/runtime/kata/protocols"' \
	  -I 'protocols "kata-agent-probe/internal/kata/protocols"' \
	  -x doc.go -x utils.go \
	  $(PROTO_AI) $(PROTO_DEMO)); \
	if [ -n "$$out" ]; then \
	  echo "FAILED: the two kata protocol trees drifted apart:" >&2; \
	  printf '%s\n' "$$out" >&2; \
	  echo "Regenerate both from the kata-containers release; do not hand-edit generated files." >&2; \
	  exit 1; \
	fi; \
	echo "kata protocols agree (import path and module-local files excepted)"

# check-citations is NOT implemented here on purpose.
#
# The citation sweep is complete: 152 stale `run.sh:N` citations across 25 files
# were converted (plus 4 more in Wave 12E and 33 in boot tests), leaving 0 stale
# citations. The 8 remaining `run.sh:<line>` citations are correct.
#
# The durable fix is to cite by SYMBOL, not by line (runtime/firecracker/
# firecracker.go, runtime/firecracker/boot/boot.go, cli/options/assets/
# assetroot.go and cli/backend/facade.go were converted that way). A mechanical
# line-number checker cannot validate symbol citations and would re-encode any
# future line drift, so do not add one.


# Builds cmd/resume-spike to the same place `install` builds aiboxd — INSIDE
# $(AIBOXD_DIR), which is the output directory this Makefile uses for the
# binaries it produces ($(AIBOXD_DIR)/aiboxd; .gitignore:2 ignores it).
#
# The target BUILDS ONLY and deliberately does not run the binary. The real run
# boots a Firecracker VM, so it needs root, KVM and the assets from `make assets`,
# and it passes -chroot-base/-cache-dir/-netns-dir, none of which have defaults
# that a Makefile may invent. Run it yourself, for example as root:
#
#   $(AIBOXD_DIR)/resume-spike -backend=real \
#     -assets-dir assets \
#     -jailer assets/firecracker-$(FC_SERIES)/release-v$(FIRECRACKER_VERSION)-$(ASSET_ARCH)/jailer-v$(FIRECRACKER_VERSION)-$(ASSET_ARCH) \
#     -firecracker assets/firecracker-$(FC_SERIES)/release-v$(FIRECRACKER_VERSION)-$(ASSET_ARCH)/firecracker-v$(FIRECRACKER_VERSION)-$(ASSET_ARCH) \
#     -kernel assets/kata/root/opt/kata/share/kata-containers/vmlinux.container \
#     -rootfs assets/kata/p1.erofs \
#     -chroot-base <reflink dir> -cache-dir <reflink dir> -dns <nameserver>
#
# Without those flags the binary's default `-backend=fake` proves the flow and its
# assertions with no KVM at all.
resume-spike: ## Build cmd/resume-spike (the preserved-disk resume proof); does not run it.
	cd $(AIBOXD_DIR) && $(GO) build -o resume-spike ./cmd/resume-spike

# go vet is a separate target because `go test` only runs a subset of vet's
# analyzers and `make test` never fails on the rest.
vet: ## go vet ./... in aiboxd and the demo modules.
	@set -e; \
	( cd $(AIBOXD_DIR) && $(GO) vet ./... ); \
	for d in $(DEMO_DIRS); do \
	  echo "go vet ./... in $$d"; \
	  ( cd "$$d" && $(GO) vet ./... ); \
	done

# The repo-wide layout guard (CONSTRAINTS.md §7) lives in its own test package.
layout-guard: ## Run the repo-wide layout guard tests.
	cd $(AIBOXD_DIR) && $(GO) test ./internal/tools/layout/tests -count=1

# Aggregate statement coverage over PRODUCTION packages. `go test -cover ./...`
# reports 0.0% for every package whose tests live in a sibling tests/ package,
# so -coverpkg is required to instrument the production package from its
# black-box tests. The generated kata protocol bindings are excluded from the
# denominator: they are not hand-written code and have no tests of their own.
# cmd/covercheck merges the per-test-binary duplicate blocks, prints the total,
# and fails when it drops below COVER_FLOOR. Raise the floor (and the matching
# number in CONSTRAINTS.md) only after improving coverage.
COVER_FLOOR ?= 82.0

cover: ## Aggregate statement coverage over production packages, failing below COVER_FLOOR.
	@set -e; \
	profile=$$(mktemp); \
	trap 'rm -f "$$profile"' EXIT; \
	cd $(AIBOXD_DIR); \
	pkgs=(); \
	while IFS= read -r p; do \
	  case "$$p" in \
	    ""|*/tests|*/tests/*|*/testkit|*/testkit/*|*/protocols|*/protocols/*|*/cli/testhelp) continue;; \
	  esac; \
	  pkgs+=("$$p"); \
	done < <($(GO) list -f '{{if .GoFiles}}{{.ImportPath}}{{end}}' ./internal/... ./cmd/...); \
	coverpkg=$$(IFS=,; echo "$${pkgs[*]}"); \
	$(GO) test -count=1 -coverpkg="$$coverpkg" -coverprofile="$$profile" ./...; \
	$(GO) run ./cmd/covercheck -profile "$$profile" -floor $(COVER_FLOOR)

# The full gate: every step the fast gate runs, named directly, plus the two
# host-dependent suites (race needs CGO, test-userns needs unprivileged user
# namespaces). The steps are listed here rather than borrowed from a second
# aggregate target because there is no longer one to borrow from: the fast gate
# is `aiboxd dev check`.
check-full: fmt vet test test-demo check-protos layout-guard cover race test-userns ## Run every gate.

# The retired fast gate refuses instead of resolving to nothing, so a stale
# `make check` fails loudly with the replacement named rather than printing
# "No rule to make target 'check'" and sending the reader to this file.
check:
	@echo "FAILED: the check target is retired; run \`aiboxd dev check\` instead" >&2
	@exit 2

# The race detector is a separate target, not a flag on `test`, for the same
# reason the artifact suite is: it needs CGO and a thread sanitizer runtime, so
# folding it into `test` would make the default gate host-dependent. But a
# `make test` that never runs -race proves NOTHING about races: it cannot fail
# on one. Run this before a release, not instead of `test`.
race: ## go test -race ./... across every package (needs CGO).
	cd $(AIBOXD_DIR) && CGO_ENABLED=1 $(GO) test -count=1 -race ./...

# internal/adapters/outbound/artifacts lchowns a layer's files to preserve its ownership;
# outside a user namespace archive.Apply hits EPERM, the tests t.Skip(), and
# `make test` cannot tell a skip from a pass. So this is a separate target
# rather than an -r on `test`: bare `go test ./...` stays privilege-free. It
# deliberately does NOT fall back to a plain run when unshare is missing --
# that would just move the silent skip under a new name. Inside `unshare -r`
# only uid 0 is mapped (uid_map "0 1000 1"), so chown to the jailer's 1000:1000
# fails with EINVAL; the boot config tests probe that and substitute their
# chown seam when it is unavailable, while the ownership contract itself stays
# asserted through the seam by stage_chown_test.go. The snapshot cleanup test
# injects its cleanup failure instead of relying on a chmod 0555 directory
# (uid 0 has CAP_DAC_OVERRIDE, so read-only permissions do not block removal).
test-userns: ## go test ./... in aiboxd inside `unshare -r`.
	@cd $(AIBOXD_DIR) && command -v $(UNSHARE) >/dev/null 2>&1 || { \
	  echo "FAILED: $(UNSHARE) not found; this target requires a user namespace" >&2; \
	  exit 1; \
	}
	cd $(AIBOXD_DIR) && $(UNSHARE) -r $(GO) test -count=1 ./...

fmt: ## Fail if anything under aiboxd or the demo modules is not gofmt-formatted.
	@out=$$($(GOFMT) -l $(AIBOXD_DIR) $(DEMO_DIRS)); \
	if [ -n "$$out" ]; then \
	  echo "FAILED: gofmt needed on:" >&2; \
	  printf '%s\n' "$$out" >&2; \
	  exit 1; \
	fi; \
	echo "gofmt clean"

# The LLM tool loop against a REAL aiboxd. It does not start or build a
# server: the operator runs `aiboxd -config <path> run` (privileged, with
# assets) and points AIBOXD_URL at it. The demo refuses a fake backend, and the
# default scenario needs fs/write, which only the real backend wires -- so there
# is no self-contained variant to provide here.
#
# SCENARIO selects the task: lorem (default, multi-step file write) or uname
# (the original single command).
#
# The provider is any OpenAI-compatible endpoint:
#   OPENAI_API_KEY   required, forwarded from the environment (the demo exits 2
#                    naming it when unset)
#   OPENAI_MODEL     required, forwarded (exits 2 when unset)
#   OPENAI_BASE_URL  optional, forwarded; defaults to https://api.openai.com/v1
#
# The demo's dependencies must be installed first: `cd demo/agent-loop && npm ci`
# (package-lock.json is committed, node_modules is not).
#
# AIBOXD_AUTH_TOKEN is FORWARDED, never defaulted — see conformance-guest.
SCENARIO ?= lorem

agent-demo: ## Run the LLM tool loop against a REAL aiboxd (SCENARIO=lorem|uname).
	@test -n "$$AIBOXD_URL" || { \
	  echo "FAILED: set AIBOXD_URL to an aiboxd running -backend=real" >&2; \
	  exit 1; \
	}
	@test -n "$$AIBOXD_AUTH_TOKEN" || { \
	  echo "FAILED: set AIBOXD_AUTH_TOKEN to the token that aiboxd was started with" >&2; \
	  exit 1; \
	}
	@test -d demo/agent-loop/node_modules || { \
	  echo "FAILED: demo/agent-loop/node_modules missing — run 'cd demo/agent-loop && npm ci' first" >&2; \
	  exit 1; \
	}
	cd demo/agent-loop && AIBOXD_AUTH_TOKEN="$$AIBOXD_AUTH_TOKEN" $(NODE) main.mjs --scenario=$(SCENARIO)

# The fetch/write/read harness: an `ai` tool loop whose model comes from an
# OPENAI-COMPATIBLE endpoint, driving curl-in-the-guest, writeFiles and
# readFile against a REAL aiboxd. Like agent-demo it starts no server: the
# operator runs `aiboxd -config <path> run` and points AIBOXD_URL at it.
#
# EVERY variable is FORWARDED, never defaulted, for the reason
# conformance-guest gives: this target cannot know the daemon's token, the
# operator's model endpoint, or the model id, and inventing any of them would
# present a credential or an endpoint the operator did not choose. The script
# itself exits 2 naming the missing variable.
#
# NO_MODEL=1 runs the three tools directly with NO `ai` call, so the sandbox
# surface is measurable with no model in the loop; its output lines are
# prefixed TOOLS-ONLY and it does not read OPENAI_*.
NO_MODEL ?=
KEEP ?=

multi-api: ## Run the fetch/write/read harness against a REAL aiboxd (NO_MODEL=1 for tools-only).
	@test -n "$$AIBOXD_URL" || { \
	  echo "FAILED: set AIBOXD_URL to an aiboxd running -backend=real" >&2; \
	  exit 1; \
	}
	@test -n "$$AIBOXD_AUTH_TOKEN" || { \
	  echo "FAILED: set AIBOXD_AUTH_TOKEN to the token that aiboxd was started with" >&2; \
	  exit 1; \
	}
	cd demo/agent-loop && \
	  AIBOXD_URL="$$AIBOXD_URL" \
	  AIBOXD_AUTH_TOKEN="$$AIBOXD_AUTH_TOKEN" \
	  OPENAI_BASE_URL="$$OPENAI_BASE_URL" \
	  OPENAI_API_KEY="$$OPENAI_API_KEY" \
	  OPENAI_MODEL="$$OPENAI_MODEL" \
	  PROBE_URL="$$PROBE_URL" \
	  $(NODE) multi-api.mjs $(if $(NO_MODEL),--no-model) $(if $(KEEP),--keep)

# The stdin measurement. Like conformance-guest and agent-demo, it does not
# start or build a server: the operator runs `aiboxd -config <path> run`
# (privileged, with assets) and points AIBOXD_URL at it. The fake backend
# drives no guest stdin pipe, so a fake run would measure nothing and the probe
# refuses that state rather than reporting a green result.
#
# It answers two questions that unit tests against a stub cannot:
#   fact 1 — does kata-agent WriteStdin reach an exec started on an earlier,
#            now-closed connection? Every dial in the adapter is per-call.
#            A failure here is a DESIGN CHANGE (hold the connection for the
#            command's lifetime), not a bug fix.
#   fact 2 — does a process exec'd with StdinPort==0 / Terminal:false get a
#            writable stdin pipe at all? GOT:[] vs GOT:[hello] is the evidence.
#
# AIBOXD_AUTH_TOKEN is FORWARDED, never defaulted — see conformance-guest.
# AIBOXD_URL is passed through so the wrapper's own 8081 default still applies
# when only the token is exported.
stdin-probe: ## Measure the stdin route against a REAL aiboxd.
	@test -n "$$AIBOXD_URL" || { \
	  echo "FAILED: set AIBOXD_URL to an aiboxd running -backend=real" >&2; \
	  exit 1; \
	}
	@test -n "$$AIBOXD_AUTH_TOKEN" || { \
	  echo "FAILED: set AIBOXD_AUTH_TOKEN to the token that aiboxd was started with" >&2; \
	  exit 1; \
	}
	AIBOXD_URL="$$AIBOXD_URL" AIBOXD_AUTH_TOKEN="$$AIBOXD_AUTH_TOKEN" ./demo/stdin-probe.sh

# ---------------------------------------------------------------------------
# VM assets for `aiboxd -backend=real`
# ---------------------------------------------------------------------------
#
# The daemon's asset defaults are consts in
# internal/adapters/inbound/cli/options/assets/assetroot.go and RealAssets() in
# internal/adapters/inbound/cli/options/assets/assets.go checks them with
# os.Stat before anything is constructed. Only FOUR are downloadable files:
#
#   1 -firecracker  assets/firecracker-$(FC_SERIES)/release-v$(FIRECRACKER_VERSION)-$(ASSET_ARCH)/firecracker-v$(FIRECRACKER_VERSION)-$(ASSET_ARCH)
#   2 -jailer       assets/firecracker-$(FC_SERIES)/release-v$(FIRECRACKER_VERSION)-$(ASSET_ARCH)/jailer-v$(FIRECRACKER_VERSION)-$(ASSET_ARCH)
#   3 -kernel       assets/kata/root/opt/kata/share/kata-containers/vmlinux.container
#                   (a symlink -> vmlinux-6.18.62-211, both from the kata tarball)
#   4 -rootfs       assets/kata/p1.erofs
#
# All four are produced by `make assets` (the `aiboxd assets` subcommand in
# internal/adapters/outbound/host/assets) from nothing: the two
# pinned release archives are downloaded, the binaries and the kernel
# extracted, and p1.erofs is CARVED out of partition 1 of the kata disk image
# (see the carve note below). No manual step remains.
#
# The other three entries the real backend checks are OPERATOR-CREATED and are NOT
# fetched here: -chroot-base and -cache-dir (no defaults, must be on a
# reflink-capable filesystem) and -netns-dir (default /var/run/netns). Create
# them yourself; this target only guarantees the four files above.
#
# Everything else in the kata tarball is deliberately NOT installed: OVMF/edk2
# .fd, System.map-*, vmlinuz-*, the initrds, kata-containers*.img and the
# qemu/cloud-hypervisor/openvmm binaries have ZERO references in the code.
# Firecracker boots with --no-api and direct kernel boot
# (runtime/firecracker/boot/launch/launch.go:73-74), so there is no firmware
# stage. The per-sandbox writable ext4 (vdb) is generated at runtime from the OCI
# image by internal/adapters/outbound/artifacts and is NOT an asset to download.
#
# assets/ IS GITIGNORED (.gitignore:11, root-anchored). These files are
# reproduced by this target, not committed.

# Provenance: https://github.com/firecracker-microvm/firecracker/releases/tag/v1.17.0
FIRECRACKER_VERSION = 1.17.0
# Provenance: https://github.com/kata-containers/kata-containers/releases/tag/4.4.0
KATA_VERSION = 4.4.0

# Firecracker publishes x86_64/aarch64 archives while Kata publishes
# amd64/arm64 archives. Detect the host once so the asset paths below and the
# Go build architecture are not tied to one host.
UNAME_M := $(shell uname -m)
ifeq ($(filter aarch64 arm64,$(UNAME_M)),)
ASSET_ARCH := x86_64
GO_ARCH := amd64
KATA_ARCH := amd64
else
ASSET_ARCH := aarch64
GO_ARCH := arm64
KATA_ARCH := arm64
endif

# The firecracker-<major.minor> series directory, derived from the version so a
# bump does not leave a second literal behind.
FC_SERIES := $(word 1,$(subst ., ,$(FIRECRACKER_VERSION))).$(word 2,$(subst ., ,$(FIRECRACKER_VERSION)))

# ASSETS_DIR is the only knob the targets below pass. The pinned checksums,
# the source URLs and the carve live in the binary (internal/adapters/outbound/host/assets/fetch): they are
# program constants so a checksum and the code that enforces it cannot drift,
# which a shell recipe's $(SHA256SUM) comparison could not guarantee.
ASSETS_DIR := assets

# ASSETS_CMD is the ONE way every assets target invokes the provisioner, so the
# targets cannot spell it differently. It runs the binary from a module directory
# the way `go run ./cmd/aiboxd` would, and passes the tree absolutely so no target
# depends on where it was invoked from.
#
# -dir is a GROUP flag and therefore precedes the verb: `aiboxd assets -dir X
# fetch`, which is the same position the standalone binary gave it.
ASSETS_CMD = cd $(AIBOXD_DIR) && $(GO) run ./cmd/aiboxd assets -dir "$(abspath $(ASSETS_DIR))"

# SCOPE OF THE EVIDENCE. The extraction paths for the kata members are verified:
# they come from `tar --use-compress-program=unzstd -tvf` against the real
# tarball, and the carve is verified against the on-disk p1.erofs (a
# byte-identical sha256). What has NOT been exercised end to end is the download
# and a fresh carve from a fresh fetch, so the first run of this target on a new
# host is the one that proves them.
#
# The work is `aiboxd assets`, not a shell recipe: the erofs rootfs has to be
# CARVED out of partition 1 of the kata disk image (docs/FEASIBILITY.md:1075 --
# the partitioned image attached whole is not bootable), and a shell target cannot
# read an MBR. `aiboxd assets status` is the "is my tree usable" check; `aiboxd
# assets verify` is the offline hash gate; `aiboxd assets clean` replaces the old
# rm -rf. The targets below are one-line wrappers: the logic is in the binary, so
# an operator runs the binary without make, it behaves the same.
#
# CWD: ASSETS_CMD runs `go run ./cmd/aiboxd` from $(AIBOXD_DIR), because go.mod
# lives in aiboxd/. The asset tree stays at the repo root, so the tree is passed
# ABSOLUTELY -- the targets no longer depend on how many `..` separate the module
# from the tree, which is what a relative -dir got wrong when the invocation moved.
assets: ## Fetch + checksum-verify the -backend=real VM assets.
	$(ASSETS_CMD) fetch

assets-status: ## Report each VM asset as present/absent and hash-match/mismatch.
	$(ASSETS_CMD) status

assets-verify: ## Hash-check the VM assets offline; no network, no writes.
	$(ASSETS_CMD) verify

assets-clean: ## Remove what fetch produced; KEEP the downloaded archives (offline re-fetch).
	$(ASSETS_CMD) clean

# -all is a FLAG ON THE `clean` VERB, and make cannot pass a verb flag: `make
# assets-clean ALL=1` sets a make variable that no recipe reads, so it silently
# does nothing. A make variable would also be indistinguishable from a typo, which
# is why the working form is a target that CARRIES the flag instead of a variable
# that has to be remembered. The next fetch after this needs network: the
# downloaded archives are what it would otherwise reuse.
assets-clean-all: ## Remove what fetch produced AND the archives; the next fetch needs network.
	$(ASSETS_CMD) clean -all

# ---------------------------------------------------------------------------
# install / uninstall
# ---------------------------------------------------------------------------
#
# WHY THIS TARGET EXISTS: `aiboxd -assets-dir` defaults to
# /usr/share/aiboxd/assets (internal/adapters/inbound/cli/options/assets/assetroot.go:13,
# pinned by TestDefaultAssetsDirIsTheInstalledTree) and contrib/aiboxd.service passes it
# absolutely on ExecStart. Nothing in the repository created that tree, so an
# operator who followed the README had a unit that refused to start for a
# missing asset. This is the missing step.
#
# THE PATHS, AND WHY EACH IS WHAT IT IS:
#
#   PREFIX          /usr/local by default, as any Makefile. The BINARY goes to
#                   $(PREFIX)/bin/aiboxd.
#   DESTDIR         empty by default, prepended to every install path. It is the
#                   packaging root: `make install DESTDIR=/tmp/stage` writes the
#                   same tree under /tmp/stage and touches no system path.
#   ASSETS_PREFIX   /usr/share/aiboxd/assets — the binary's OWN compiled-in
#                   default, not a second opinion. It defaults from PREFIX only
#                   in the sense that it does NOT: hard-coding it here is the
#                   point, because internal/adapters/inbound/cli/options/assets/assetroot.go:13 hard-codes it too.
#                   A PREFIX-driven assets path (/usr/local/share/...) would be
#                   the exact defect this target exists to prevent — a unit and
#                   a binary that disagree about where the assets are. Override
#                   it together with -assets-dir in the config, never alone.
#
# THE UNIT IS REWRITTEN, NOT COPIED. contrib/aiboxd.service ships three
# placeholders because none of the install paths is known at build time; its
# ExecStart line reads
#   <BINARY> -config <CONFIG_PATH> run -assets-dir=<ASSETS_DIR>
# Installing the file verbatim would give systemd a path literally containing
# "<BINARY>", "<CONFIG_PATH>" or "<ASSETS_DIR>". The recipe therefore generates
# the installed unit from the shipped one with those three tokens substituted,
# and installs it atomically through a temp file. The values come from the
# install options, not from this Makefile: internal/adapters/outbound/host/install/install.go:140-169
# checks that all three placeholders are present and replaces them with the LIVE paths
# (never the DESTDIR-prefixed ones) — <BINARY> with <prefix>/bin/aiboxd, the
# WHOLE binary path and not a prefix the template appends to; <CONFIG_PATH> with
# <configdir>/config.toml; <ASSETS_DIR> with --assets-prefix. So a --configdir or
# --assets-prefix install writes a unit that points at what it actually
# installed, and the config path and -assets-dir in ExecStart are rewritten too
# rather than being assumed already absolute.
#
# THE ASSETS ARE NOT `assets/` AS A TREE. That directory is 1.3 GB and most of it
# is INPUT to internal/adapters/outbound/host/assets, not something the daemon reads:
#
#   kata/kata-static-<v>-amd64.tar.zst   999 MB  INPUT  (inputArchives)
#   kata/rootfs-extracted/               156 MB  scratch from an extraction
#   firecracker/, boot/, rpm/                  scratch trees, not installed
#
# derivedPaths() in internal/adapters/outbound/host/assets/clean.go and the
# daemon's own preflight (RealAssets in
# internal/adapters/inbound/cli/options/assets/assets.go) agree on the four asset
# paths; the asset plan produces exactly FIVE files, and those five are what
# INSTALL_ASSETS lists and what gets installed. They total ~138 MB, almost all of
# it p1.erofs and the kernel. vmlinux.container is the SYMLINK the daemon's
# -kernel default uses; it is copied with install -l semantics preserved by
# installing the target first and the link second, so the link never dangles in a
# half-written tree.

PREFIX ?= /usr/local
DESTDIR ?=
# Must equal internal/adapters/inbound/cli/options/assets/assetroot.go:13
# (installedAssetsDir). Verified by
# TestInstallTargetPathsAgreeWithTheUnit, which fails if the unit and this
# disagree.
ASSETS_PREFIX ?= /usr/share/aiboxd/assets
# The systemd unit directory. Debian and Fedora both read /usr/lib/systemd/system;
# `make install PREFIX=/usr` is the usual packaging invocation.
UNITDIR ?= $(PREFIX)/lib/systemd/system
CONFIGDIR ?= /etc/aiboxd

# The five outputs of the asset plan are listed HERE for the reader, and the
# authoritative copy is Assets in internal/adapters/outbound/host/install/install.go: the binary copies
# exactly those, and TestInstallTargetPathsAgreeWithTheUnit reads this variable to
# keep the two in step. There is no shell loop over it any more.
INSTALL_ASSETS := \
	firecracker-$(FC_SERIES)/release-v$(FIRECRACKER_VERSION)-$(ASSET_ARCH)/firecracker-v$(FIRECRACKER_VERSION)-$(ASSET_ARCH) \
	firecracker-$(FC_SERIES)/release-v$(FIRECRACKER_VERSION)-$(ASSET_ARCH)/jailer-v$(FIRECRACKER_VERSION)-$(ASSET_ARCH) \
	kata/root/opt/kata/share/kata-containers/vmlinux-6.18.62-211 \
	kata/root/opt/kata/share/kata-containers/vmlinux.container \
	kata/p1.erofs

# INSTALL_CMD is the one invocation install and uninstall share, so the two cannot
# spell the layout differently. The binary builds nothing: it copies an
# already-built aiboxd, so the target builds first and then hands it over.
#
# Everything the recipe used to do in shell -- the <BINARY> substitution, the
# generated config example, the five-asset copy and the kernel symlink -- is in
# internal/adapters/outbound/host/install/install.go, which is why there is no node(1) or install(1) here.
INSTALL_CMD = cd $(AIBOXD_DIR) && $(GO) run ./cmd/aiboxd

install: ## Install the binary, unit, config and assets.
	cd $(AIBOXD_DIR) && $(GO) build -o aiboxd ./cmd/aiboxd
	$(INSTALL_CMD) install -prefix "$(PREFIX)" -destdir "$(DESTDIR)" \
	  -assets-prefix "$(ASSETS_PREFIX)" -assets-dir "$(abspath $(ASSETS_DIR))" \
	  -unitdir "$(UNITDIR)" -configdir "$(CONFIGDIR)" -binary "$(abspath $(AIBOXD_DIR)/aiboxd)"

uninstall: ## Remove exactly what `install` wrote.
	$(INSTALL_CMD) uninstall -prefix "$(PREFIX)" -destdir "$(DESTDIR)" \
	  -assets-prefix "$(ASSETS_PREFIX)" -unitdir "$(UNITDIR)" -configdir "$(CONFIGDIR)"

uninstall-purge: ## uninstall plus config.toml, the state directory and the log file.
	$(INSTALL_CMD) uninstall -prefix "$(PREFIX)" -destdir "$(DESTDIR)" \
	  -assets-prefix "$(ASSETS_PREFIX)" -unitdir "$(UNITDIR)" -configdir "$(CONFIGDIR)" -purge
