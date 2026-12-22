# agent-loop

A real LLM tool loop against a real sandbox: one `generateText` call that may
take several steps, tools the model chooses to invoke, and those tools doing
work inside a `@vercel/sandbox` sandbox backed by `aiboxd` with
`-backend=real`.

```
OpenAI-compatible provider -> generateText -> tools
     -> Sandbox.runCommand / Sandbox.fs.writeFile
     -> aiboxd -backend=real -> a real microVM
```

The default scenario is a multi-step task: the model must write a lorem-ipsum
`README.md` at `/vercel/sandbox/notes/README.md` and verify it from inside the
guest. The prompt states the outcome, never the steps, so the model has to
choose the sequence.

## Scenarios

| Scenario | How to select | What it proves |
|---|---|---|
| `lorem` (default) | `--scenario=lorem`, `AGENT_SCENARIO=lorem`, or nothing | The model's `write_file` (`Sandbox.fs.writeFile`) landed at the requested path in a real guest — on 2026-12-18 the first `write_file` created the missing parent itself — and the guest held the 441-byte file the harness's own `cat` read back. See "What a passing `lorem` run proves". |
| `uname` | `--scenario=uname` or `AGENT_SCENARIO=uname` | One tool call reaches the guest (the original demo). |

The flag wins over the environment variable; the environment variable wins over
the default. An unknown value is a usage error and exits `2`.

## Tools

| Tool | SDK call | Purpose |
|---|---|---|
| `run_in_sandbox` | `Sandbox.runCommand({cmd, args, timeoutMs})` | Run a program with argv, no shell. |
| `write_file` | `Sandbox.fs.writeFile(path, content)` | Write a file at an absolute guest path. |
| `read_file` | `Sandbox.fs.readFile(path, "utf8")` | Read a file back as text. Offered in the `lorem` toolset; the SDK's `fs.readFile` is guest-verified by `make conformance-fs`, though the 2026-12-18 `lorem` run did not call this tool — see below. |

`read_file` is **restored** to the `lorem` toolset. It was withdrawn on the stated
premise that `fs/read` **has no handler** in `aiboxd` — that premise is false.
`fs/read` is implemented (`aiboxd/internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:113-155`)
and bound in the route table (`internal/adapters/inbound/daemon/router_routes.go:116`), wired for `-backend=real`
via `SetFileSystem` (`aiboxd/internal/adapters/inbound/cli/daemonrun/serve.go:98-108`); its typed `501` is
only the fake-backend symptom, where no guest file system is wired. The tool is
therefore offered again, and the `501`-diagnosis branch that existed to explain
its absence is gone.

What is **not** claimed: the `read_file` **tool** has not been chosen by a model
in a recorded run (the 2026-12-18 `lorem` run offered it and did not call it).
The underlying SDK call is exercised on a live guest by `make conformance-fs`
(13/13, `fs.readFile` returned the 1040-character text and the 200,000-byte
Buffer byte-identically).

The filesystem methods and their signatures were read from the installed
`.d.ts`, not remembered: `readonly fs: FileSystem` (`sandbox.d.ts:401`),
`readFile(path, options?)` (`filesystem.d.ts:52-59`), and
`writeFile(path, data, options?)` (`filesystem.d.ts:67-70`). The write is not a
raw path POST — it goes through `sandbox.writeFiles` with `extractDir: "/"` and
the session cwd (`session.js:448-456`), so an absolute path is taken as written.
`writeFile` sends one tar entry with no parent directories, and `fs/write` runs
`mkdir -p` for the entry's parent before staging it
(`aiboxd/internal/domain/guestfs/write_argv.go` `FileWriteCommands`), so a write into a
missing directory lands; the 2026-12-18 run did exactly that without a separate
`mkdir` (see below).

`stopWhen` is `stepCountIs(8)`, and the run prints the step count it actually
used. The model is not told how many steps to take.

## Prerequisites

- A `aiboxd` built from this repo, started **with `-backend=real`**, under
  root, with the demo assets in place. That backend boots real microVMs; the
  fake backend cannot serve a file write at all (see below).
- `AIBOXD_URL` — the base URL that `aiboxd` is serving on.
- `AIBOXD_AUTH_TOKEN` — the token `aiboxd` was started with (`-auth-token`
  or the environment variable of the same name). Required: every tool call goes
  through the daemon's Bearer gate, which runs before every route. The demo
  exits `2` naming the variable if it is unset.
- `OPENAI_API_KEY` and `OPENAI_MODEL` are required; the demo exits `2` naming a
  missing variable. `OPENAI_BASE_URL` is optional and defaults to
  `https://api.openai.com/v1`.

## Run it

```sh
cd demo/agent-loop && npm ci          # once (uses the committed package-lock.json)

AIBOXD_AUTH_TOKEN=<token> AIBOXD_URL=http://127.0.0.1:<port> node demo/agent-loop/main.mjs
AIBOXD_AUTH_TOKEN=<token> AIBOXD_URL=http://127.0.0.1:<port> node demo/agent-loop/main.mjs --scenario=uname
```

or, from the repo root (the target requires `AIBOXD_URL` and
`AIBOXD_AUTH_TOKEN`, forwards the token, and does not start a server itself):

```sh
AIBOXD_AUTH_TOKEN=<token> AIBOXD_URL=http://127.0.0.1:<port> make agent-demo
AIBOXD_AUTH_TOKEN=<token> AIBOXD_URL=http://127.0.0.1:<port> make agent-demo SCENARIO=uname
```

## What a passing `lorem` run proves

On 2026-12-18, against a `-backend=real` daemon, one run did this: 4 steps
(`finishReason: stop`) in sandbox `sb-6`, model `DeepSeek-V4.1-Flash-1214`. The
model called `write_file` for `/vercel/sandbox/notes/README.md` first — it
landed and created the missing parent `/vercel/sandbox/notes` itself — then ran
`ls -l /vercel/sandbox/notes/README.md` (`-rw-r--r-- 1 root root 441`), `cat`
(the 7 lines matched what was written) and `wc -l -w -c` (`7 67 441`), all from
the guest. `read_file` was offered and not used.

The proof of the file is not the model's account of it — the harness issued its
own `cat` after the loop (step 5 below), printed `exitCode: 0`, and matched the
bytes against what the tool was handed. A model that claimed success and wrote
nothing fails there.

**What it proves about `fs.writeFile`.** `fs/write` delivers by `Exec` inside the
container (the same path `fs/mkdir` and `fs/read` use), and `make conformance-fs`
guest-verifies `fs.writeFile`, `fs.readFile` and `fs.mkdir` directly — 13/13 on
2026-12-18, including a 1040-byte write and a 200,000-byte 3-chunk write whose
guest `md5sum`/`wc -c` matched. This `lorem` run is consistent with that: the
first `write_file` landed with no separate `mkdir`, and `fs/write` runs
`mkdir -p` for the entry's parent before staging
(`aiboxd/internal/domain/guestfs/write_argv.go` `FileWriteCommands`). The 2026-12-17 run
(8 steps, 835 bytes) predates the `Exec` delivery and is superseded history.

It cannot pass against the doubles: `fs/write` answers `501` unless
`-backend=real` wires the guest file system, so no file exists to `cat` back.

## How the exit status is derived

The exit status never depends on what the model says. A throw inside a tool's
`execute()` does **not** fail `generateText` — the `ai` SDK records it as an
error tool result and returns normally — so the model can read a refusal, agree
with it in prose, and still finish. Everything below runs after the loop and
decides the outcome:

1. **A filesystem 501 fails the run and is named.** Under the fake backend,
   every fs tool (`write_file`, `read_file`) gets a typed `501 not_implemented`
   from its handler. The demo reports it as *the fake backend*, pointing at
   `-backend=real`, not as a generic error.
2. **Every recorded command is re-checked** with `detectFakeBackend`, including
   the verification command issued in step 5.
3. **No file written -> fail.** If `write_file` was never called successfully,
   the run fails regardless of the model's summary.
4. **Wrong path -> fail.** The file written must be the scenario's target.
5. **A real `cat`, issued from here.** After the loop the demo runs
   `cat /vercel/sandbox/notes/README.md` through `sandbox.runCommand` and prints
   the guest's actual output and exit code. A non-zero exit fails the run.
6. **Content must match.** The guest's bytes are compared to the content the
   write tool was handed. A model that claims success but wrote an empty file
   fails here. This is a check on the guest's state; `fs/write`'s delivery is
   separately guest-verified by `make conformance-fs`.

Exit `0` therefore means: a real guest was exercised, the file exists at the
target path, and its contents match the content the write tool was handed.
`fs/write` delivery is guest-verified by `make conformance-fs` (13/13). Exit `1`
is a failure; exit `2` is a usage error; exit `3` means the API key leaked into
the output.

## What it refuses

1. **The model never uses a tool.** If it answers with prose and no tool call,
   the demo fails. A description of a sandbox is not a result from one.
2. **The backend is the fake.** `aiboxd`'s fake backend never reads the
   command; it pops a two-step queue — `hello\n`/exit 0, then empty/exit 7
   (`aiboxd/internal/composition/wiring/wiring.go:223-230`). When a result is exactly that
   script and the command could not plausibly have produced it, the demo fails.
   A real guest that legitimately prints `hello\n` or exits 7 is not rejected.
3. **The fake backend cannot serve the filesystem routes.** All three are wired
   only for `-backend=real`, through one `SetFileSystem` call
   (`aiboxd/internal/adapters/inbound/cli/daemonrun/serve.go:98-108`; `aiboxd/internal/composition/wiring/wiring.go:158-163` returns nil for any
   other backend), so under the doubles each one's registered handler answers a
   typed `501` — not a nil route, and not a backend-independent refusal. All
   three are implemented (`aiboxd/internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:77-105`
   and `aiboxd/internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go:113-155` for `fs/mkdir` and `fs/read`) and guest-verified by
   `make conformance-fs` (13/13). The `lorem` scenario can therefore never
   succeed against the doubles, and the demo says so by name.

   The `read_file` withdrawal was justified here on the claim that a `501` from
   `fs/read` was the missing handler rather than a fake backend. That claim is
   false: `fs/read` is implemented and bound (`internal/adapters/inbound/daemon/router_routes.go:116`), and its
   `501` is precisely the fake-backend symptom. The tool has been restored to the
   `lorem` toolset and the code branches that explained its absence are removed.
   The SDK's `fs.readFile` is guest-verified by `make conformance-fs`; the
   `read_file` tool has not been chosen by a model in a recorded run (it was
   offered and unused in the 2026-12-18 `lorem` run).

## Environment variables

| Variable | Required | Meaning |
|---|---|---|
| `AIBOXD_URL` | yes | Base URL of the running `aiboxd`, e.g. `http://127.0.0.1:8080`. |
| `AIBOXD_AUTH_TOKEN` | yes | The token `aiboxd` was started with. Every tool call passes through the daemon's Bearer gate; unset is a usage error (exit `2`). |
| `AGENT_SCENARIO` | no | `lorem` (default) or `uname`. `--scenario=` overrides it. |
| `OPENAI_API_KEY` | yes | Provider API key. Read only from this variable; if unset the demo exits `2` naming it. |
| `OPENAI_BASE_URL` | no | Provider base URL. Defaults to `https://api.openai.com/v1`. |
| `OPENAI_MODEL` | yes | Model ID served by `OPENAI_BASE_URL`; unset exits `2`. |
| `AIBOXD_COMMAND_TIMEOUT_MS` | no | Per-command timeout. Defaults to `20000`. |

## The key

The key is never written to a file. Every line the program emits — including
errors and anything the underlying SDK throws — passes through a redactor that
replaces the key with `***`, and the program asserts that the key does not
appear in its accumulated output before exiting.
