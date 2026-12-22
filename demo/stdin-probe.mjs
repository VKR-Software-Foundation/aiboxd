// Probe: does `POST /v2/sandboxes/sessions/{sessionID}/cmd/{cmdID}/stdin`
// work end to end against a REAL guest, through the REAL SDK?
//
// This is INSTRUMENTATION for a measurement, not a feature. It answers exactly
// two questions that have never been observed on a real microVM:
//
//   FACT (1) FRESH DIAL — every dial in the kata adapter is per-call and
//     closed after use. Does kata-agent `WriteStdin` reach an exec that was
//     started on an EARLIER, NOW-CLOSED connection? If it does not, stdin is
//     impossible without holding the connection for the command's lifetime,
//     which is a design change, not a bug fix.
//     Client-side evidence: TWO separate writeStdin calls both land. The
//     second write happens after the first request has completed and its
//     socket is gone, so a per-connection exec key would surface as a failure
//     on write #2 while write #1 succeeded.
//
//   FACT (2) WRITABLE PIPE — does a process exec'd with `StdinPort == 0` and
//     `Terminal: false` get a real stdin pipe at all? Evidence: the guest's
//     `read` returns the bytes. The `GOT:[]` vs `GOT:[hello]` distinction IS
//     the finding: an empty bracket means the write was accepted and swallowed
//     (no writer), a populated bracket means a pipe existed and delivered.
//     Asserted on the COMPLETE post-exit replay, so a slow guest cannot be
//     reported as a missing pipe.
//
// A dial-level probe would answer both but would NOT exercise the ledger,
// which is where a silent retry bug would double-write. So this goes through
// the HTTP route via the public SDK, and the ledger is exercised by the
// chunked large-payload case below.
//
// The SDK API used here was READ from the installed package, not remembered.
// See the "SDK API EVIDENCE" block below for path:line.
//
// Usage:
//   AIBOXD_URL=http://127.0.0.1:8081 AIBOXD_AUTH_TOKEN=<token> \
//     node demo/stdin-probe.mjs
//
// Output: one `PASS <what> [fact-N]` or `FAIL <what> [fact-N] — <observed>`
// line per assertion, then a summary. Exit is non-zero if ANY assertion failed.

import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";

// RESOLVING THE SDK WITHOUT ADDING A DEPENDENCY
//
// This file lives in demo/, a sibling of demo/agent-loop/, and demo/ has no
// package.json — so a bare `import "@vercel/sandbox"` fails with
// ERR_MODULE_NOT_FOUND (verified: it does). The repo's established pattern is
// one package.json per Node entry point (conformance/package.json,
// demo/agent-loop/package.json), each declaring "@vercel/sandbox": "5.4.0".
//
// The brief fixes this path at demo/stdin-probe.mjs and forbids adding
// dependencies, so this resolves the @vercel/sandbox that IS already installed
// under demo/agent-loop/node_modules rather than installing a second copy or
// adding a package.json. Both installed copies are v5.4.0 and byte-identical
// (demo/agent-loop/node_modules/@vercel/sandbox/package.json and
// conformance/node_modules/@vercel/sandbox/package.json both read 5.4.0), so
// this is the same SDK the agent demo and the conformance suite drive.
//
// If neither install is present, the import below throws and the probe stops
// with that error — it does not fall back to inventing a call shape.
const here = fileURLToPath(new URL(".", import.meta.url));
const requireFromAgentLoop = createRequire(new URL("./agent-loop/package.json", import.meta.url));

let Sandbox;
try {
  ({ Sandbox } = requireFromAgentLoop("@vercel/sandbox"));
} catch (e) {
  process.stderr.write(
    `FAILED: cannot load @vercel/sandbox from ${here}agent-loop/node_modules (${e?.code ?? e?.message}). ` +
      "It is installed by `npm ci` in demo/agent-loop. The probe deliberately does not install " +
      "anything or fall back to a guessed API shape.\n",
  );
  process.exit(2);
}

// ------------------------------------------------------------ SDK API EVIDENCE
//
// Read from conformance/node_modules/@vercel/sandbox (v5.4.0, same version as
// demo/agent-loop/node_modules), NOT guessed:
//
//   - The stdin surface is `Command.writeStdin` / `Command.closeStdin`:
//       command.d.ts:250-272  writeStdin(data: string|Uint8Array, opts?): Promise<void>
//                             "The command must have been started with
//                              `stdin: true` and `detached: true`." (:250-251)
//       command.d.ts:281-283  closeStdin(opts?): Promise<void>
//       command.d.ts:259-261  documented shape:
//                             const cmd = await sandbox.runCommand({cmd:"cat", stdin:true, detached:true})
//                             await cmd.writeStdin("hello\n"); await cmd.closeStdin()
//
//   - `runCommand` params carry it:
//       session.d.ts:22       interface RunCommandParamsBase
//       session.d.ts:47-61    `stdin?: boolean | Readable` — "If true, keep the
//                             command's stdin open ... Requires `detached: true`."
//       sandbox.d.ts:879      runCommand(params: RunCommandParams): Promise<CommandFinished>
//
//   - `stdin: true` without `detached: true` is a THROWN TypeError, refused
//     client-side before any request:
//       session.js:262        `if (params.stdin === true && wait) throw new TypeError(...)`
//     where `wait = params.detached ? false : true` (session.js:258).
//
//   - A detached command is NOT CommandFinished; it is a live `Command`, and
//     its exit code comes from `await cmd.wait()`:
//       command.d.ts:165-186  `wait()` — "useful for detached commands"
//       command.d.ts:296-301  CommandFinished, where exitCode is populated
//
//   - Output of a live detached command is read via `cmd.logs()`:
//       command.d.ts:160-164  logs(opts?): AsyncGenerator<LogOutputLine,...>
//       command.js:134-141    forwards to client.getLogs(...)
//     The daemon serves that as a FINITE NDJSON replay of the lines buffered so
//     far (aiboxd/.../handlers_command.go:486-497), so a logs() call returns
//     immediately and says nothing about output not yet written. That is why
//     this probe asserts on guest output only AFTER the command has exited: a
//     pre-exit replay is a prefix, and a prefix cannot distinguish "not yet"
//     from "never". See the block above probeSmallWrites.
//
//   - Large writes are chunked by the SDK at 512 KiB per request:
//       command.js:14         const STDIN_CHUNK_BYTES = 512 * 1024;
//       command.js:308-319    `for (let i=0; i<bytes.length; i+=STDIN_CHUNK_BYTES)`
//                             → client.writeCommandStdin({data, offset})
//     A 200 KiB payload is therefore ONE request (below one chunk), so it tests
//     "large single write over stdin" and NOT the chunk loop. Both cases are
//     run: 200 KiB (single write) and 1.5 MiB (three chunks), because the
//     ledger is only exercised when more than one chunk is in play.
//
//   - The stdin protocol has NO application-level offset on the wire from this
//     client on a first write, so this probe does not assert on
//     offsets; it asserts on bytes that arrive at the guest.

// ---------------------------------------------------------------- the guards

// The sandbox token is the credential for a root-owned control plane. It must
// never be printed, and an SDK error that echoes the Authorization value must
// not print it either. Same shape as demo/agent-loop/main.mjs:55-87.
let AIBOXD_TOKEN = "";

function redact(s) {
  let text = String(s);
  if (AIBOXD_TOKEN.length >= 8) text = text.split(AIBOXD_TOKEN).join("***");
  return text;
}

const printed = [];
function out(line = "") {
  printed.push(String(line));
  process.stdout.write(redact(String(line)) + "\n");
}
function errLine(line = "") {
  printed.push(String(line));
  process.stderr.write(redact(String(line)) + "\n");
}

const AIBOXD_TOKEN_ENV = "AIBOXD_AUTH_TOKEN";
// NOT trimmed, deliberately: the daemon compares the configured token verbatim
// (aiboxd/internal/adapters/inbound/cli/options/auth/auth.go ResolveAuthToken), so trimming would make a padded
// token pass this check and then 401 every request. Mirrors
// conformance/guest.mjs:42-48 and demo/agent-loop/main.mjs:131-136.
AIBOXD_TOKEN = process.env[AIBOXD_TOKEN_ENV] ?? "";
if (AIBOXD_TOKEN.trim() === "") {
  errLine(
    `usage: ${AIBOXD_TOKEN_ENV}=<token> AIBOXD_URL=http://127.0.0.1:<port> ` +
      "node demo/stdin-probe.mjs  (against aiboxd -backend=real)",
  );
  errLine(
    `FAILED: ${AIBOXD_TOKEN_ENV} is not set. aiboxd requires a bearer token on every ` +
      "request and refuses to start without one, so this must be the SAME value the daemon " +
      "was started with. The value is not printed.",
  );
  process.exit(2);
}

const AIBOXD_URL = process.env.AIBOXD_URL?.trim();
if (!AIBOXD_URL) {
  errLine(
    `usage: ${AIBOXD_TOKEN_ENV}=<token> AIBOXD_URL=http://127.0.0.1:<port> ` +
      "node demo/stdin-probe.mjs  (against aiboxd -backend=real)",
  );
  errLine(
    "FAILED: AIBOXD_URL is not set. Point it at an aiboxd serving REAL microVMs " +
      "(-backend=real); the fake backend drives no guest stdin pipe, so this probe " +
      "would measure nothing there.",
  );
  process.exit(2);
}

const COMMAND_TIMEOUT_MS = Number(process.env.AIBOXD_COMMAND_TIMEOUT_MS ?? 60_000);
const IMAGE = process.env.AIBOXD_IMAGE?.trim() || "vercel/sandbox/universal:latest";

// Same client shape as demo/agent-loop/main.mjs:353-358 and
// conformance/live.mjs:44-48: get-credentials.js:110-120 requires
// token+teamId+projectId next to a custom baseUrl.
const sandboxOpts = {
  baseUrl: AIBOXD_URL,
  token: AIBOXD_TOKEN,
  teamId: "team_dummy",
  projectId: "prj_dummy",
};

// ------------------------------------------------------------- assertions

// Every result is one line. `fact` names WHICH of the two questions the line
// bears on, because a bare PASS/FAIL would not say what was learned.
const results = [];

function pass(what, fact, detail = "") {
  const suffix = detail ? ` — ${detail}` : "";
  out(`PASS ${what} [fact-${fact}]${suffix}`);
  results.push({ ok: true, what, fact });
}

function fail(what, fact, observed) {
  out(`FAIL ${what} [fact-${fact}] — ${observed}`);
  results.push({ ok: false, what, fact, observed });
}

// Runs `fn`, and on a throw records a FAIL with the actual error text. A thrown
// error IS the observation for a probe: it is what the guest/daemon/SDK did.
async function check(what, fact, fn) {
  try {
    await fn();
  } catch (e) {
    const msg = e?.cause ? `${e?.message ?? e} (cause: ${e.cause?.message ?? e.cause})` : (e?.message ?? String(e));
    fail(what, fact, `threw ${e?.name ?? "Error"}: ${msg}`);
  }
}

// A wall-clock budget for the small requests (a writeStdin, a closeStdin) and the
// post-exit replay convergence. The probe does not POLL for guest output while the
// command is still running: /logs is a finite replay, so a pre-exit poll only races
// the guest (see probeSmallWrites). Convergence happens after exit, where the
// question "is the record caught up with the daemon's drain?" is answerable.
const WAIT_BUDGET_MS = 15_000;

// Reads a FINISHED command's replay until it holds every needle.
//
// Exit is observed before the record is full: detach() records the exit code at
// handlers_command.go:425 and then drains the remaining chunks into the record
// (:427-435), so the first /logs after an exit can legitimately be a prefix. This
// re-reads instead of sleeping — each read is a complete finite replay
// (handlers_command.go:486-497), so a longer body IS more output.
//
// It deliberately does NOT use stdout()/output(): those go through
// getCachedOutput (command.js:189-216), which resolves outputCache ONCE and only
// clears it on error (:211-213), so a SECOND stdout() call replays the FIRST,
// possibly partial, body forever. That would turn convergence into a no-op that
// returns a stale prefix. finished.logs() issues a fresh /logs request on every
// call (command.js:134-141), which is what a re-read needs. CommandFinished
// inherits logs(): command.js:401 `class CommandFinished extends Command`.
//
// The loop ends for either of two reasons, both bounded:
//   - every needle is present: done, whatever else may still be draining;
//   - the budget is spent: the replay is final as far as this probe can tell, and
//     the callers judge what it actually holds.
async function settleOutput(finished, needles, { budgetMs = WAIT_BUDGET_MS } = {}) {
  const deadline = Date.now() + budgetMs;
  let last = "";
  for (;;) {
    let text = "";
    for await (const line of finished.logs()) {
      if (line.stream === "stdout") text += line.data;
    }
    // A transport hiccup must not make the replay look shorter than it was.
    if (text.length > last.length) last = text;
    if (needles.every((n) => last.includes(n))) return last;
    if (Date.now() >= deadline) return last;
    await new Promise((r) => setTimeout(r, 50));
  }
}

// Wraps an async function with a hard deadline so a wedged guest cannot hang
// the probe forever. It does NOT cancel the SDK call (there is no signal to
// give it here); it just stops the probe from waiting on it.
function withDeadline(promise, ms, what) {
  let timer;
  const deadline = new Promise((_, reject) => {
    timer = setTimeout(() => reject(new Error(`${what} did not complete within ${ms}ms`)), ms);
  });
  return Promise.race([promise, deadline]).finally(() => clearTimeout(timer));
}

// ---------------------------------------------------------------- the probe

let sandbox = null;

async function main() {
  out(`aiboxd  : ${AIBOXD_URL}`);
  out(`image     : ${IMAGE}`);
  out(`auth token: from ${AIBOXD_TOKEN_ENV} (redacted; any occurrence prints as ***)`);
  out("");

  sandbox = await Sandbox.create({
    ...sandboxOpts,
    image: IMAGE,
    timeout: COMMAND_TIMEOUT_MS * 4,
  });
  out(`created sandbox: ${sandbox.name}`);
  out("");

  await probeSmallWrites(sandbox);
  await probeLargeSingleWrite(sandbox);
  await probeChunkedWrite(sandbox);

  // ------------------------------------------------------------- the verdict
  out("");
  const failed = results.filter((r) => !r.ok);
  const byFact = (n) => {
    const facts = results.filter((r) => r.fact === n);
    return `${facts.filter((r) => r.ok).length}/${facts.length} passed`;
  };
  out(`summary: ${results.length - failed.length}/${results.length} assertions passed ` +
    `(fact-1 ${byFact(1)}, fact-2 ${byFact(2)})`);

  if (failed.length > 0) {
    out("");
    out("WHAT A FAILURE MEANS:");
    if (failed.some((r) => r.fact === 1)) {
      out(
        "  fact-1 (fresh dial) FAILED: a write to a command started on an earlier, now-closed " +
          "connection did not land. kata keys execs per-connection, so the current per-call " +
          "dial design cannot support stdin. The fix is a DESIGN CHANGE — the connection must " +
          "outlive the command — not a bug fix in this route.",
      );
    }
    if (failed.some((r) => r.fact === 2)) {
      out(
        "  fact-2 (writable pipe) FAILED: the guest's `read` did not receive the bytes. Either " +
          "the process was started without a stdin pipe (StdinPort==0 / Terminal:false gave no " +
          "writer), or the write was accepted and swallowed. GOT:[] vs GOT:[hello] is the " +
          "evidence that distinguishes those two.",
      );
    }
    process.exitCode = 1;
  }
}

// FACT 1's client-side test: two writes in SEPARATE requests, both landing, with
// the pipe still open in between. FACT 2's test: the guest's `read` returns the
// bytes rather than an empty bracket.
//
// WHY THIS ASSERTS ONLY AFTER THE COMMAND EXITED
//
// The first version of this function asserted on an INTERIM poll: write #1, then
// waitForOutput(cmd, "GOT:"). That failed on a real run — `GOT:` never showed up
// within 15 s — while the very next assertion saw `GOT2:[world]`. Those two
// cannot both be true of a guest running
//   'read line; echo "GOT:[$line]"; read line2; echo "GOT2:[$line2]"'
// because GOT2 is only reached after read #1 consumed a line and the first echo
// ran. So the interim poll measured the PROBE's timing, not the route:
//
//   - /logs is a FINITE replay of what the record holds right now:
//     handlers_command.go:486 takes rec.snapshot() once and the response ends
//     (`return nil`, :497). It does not wait, block, or open a tail.
//   - rec.snapshot() copies the lines buffered SO FAR (command_registry.go:138-148).
//   - The SDK reads that body to EOF and returns (api-client.js:542-556), with no
//     "keep polling until the command ends" step.
//   An empty snapshot is therefore CORRECT whenever the guest has not yet
//   written, and it is indistinguishable from "the guest will never write".
//   Polling it proves nothing about the route and can only race.
//
// After the command has exited the replay is complete, so both echoes can be
// asserted at once and a genuine loss still reddens:
//   - `GOT:[]` means stdin was a pipe that delivered nothing (fact 2 negative).
//   - a missing/reordered `GOT:[hello]` means the first write was accepted by the
//     route but never reached the guest (fact 2 negative, the exact question).
//   - a missing `GOT2:[world]` means the pipe did not survive to the second write
//     (fact 1 negative).
// A LATE first echo is no longer a failure; only an absent one is.
async function probeSmallWrites(sb) {
  out("--- small writes: does a second write land on a command started earlier? ---");

  // The guest reads TWO lines and echoes each, so the SECOND echo can only
  // appear if the pipe was still writable after the first write's request had
  // completed and its connection was closed.
  const SCRIPT = 'read line; echo "GOT:[$line]"; read line2; echo "GOT2:[$line2]"';

  let cmd = null;
  await check("start a detached stdin command", 2, async () => {
    cmd = await sb.runCommand({
      cmd: "/bin/sh",
      args: ["-c", SCRIPT],
      detached: true, // session.js:258 — required with stdin:true
      stdin: true, // session.d.ts:47-61 — keeps the command's stdin open
      timeoutMs: COMMAND_TIMEOUT_MS,
    });
    if (!cmd || typeof cmd.writeStdin !== "function" || typeof cmd.closeStdin !== "function") {
      throw new Error(
        `runCommand returned something without writeStdin/closeStdin (cmdId ${cmd?.cmdId ?? "?"}); ` +
          "the SDK's stdin surface is not exposed on this object",
      );
    }
    pass("runCommand({detached:true, stdin:true}) returned a Command with writeStdin/closeStdin", 2,
      `cmdId ${cmd.cmdId}`);
  });
  if (!cmd) return;

  // Write #1. Whether the bytes ever reach the guest is asserted below, where
  // the answer is knowable without a race; here only ACCEPTANCE is claimed.
  await check("first writeStdin is accepted", 2, async () => {
    await withDeadline(cmd.writeStdin("hello\n"), WAIT_BUDGET_MS, "writeStdin #1");
    pass("first writeStdin resolved (bytes accepted by the route)", 2);
  });

  // Write #2, in a SEPARATE request, after #1's connection is gone. This is
  // fact 1's whole point — and its acceptance is asserted here, from the
  // request's own outcome, not from the replay.
  await check("second writeStdin is accepted on the SAME command", 1, async () => {
    await withDeadline(cmd.writeStdin("world\n"), WAIT_BUDGET_MS, "writeStdin #2");
    pass("second writeStdin resolved: the exec started on an earlier, now-closed dial is still addressable", 1);
  });

  // Close stdin and let the command run to EOF. Nothing is asserted about the
  // output before this point: before exit the replay is a prefix, and a prefix
  // cannot tell "not yet" from "never".
  //
  // closeStdin must also let the command reach EOF; if it does not, the close
  // did not land on the guest's pipe and `wait()` would hang, which is the
  // finding and is reported rather than waited out.
  let finished = null;
  await check("closeStdin lets the command exit", 1, async () => {
    await withDeadline(cmd.closeStdin(), WAIT_BUDGET_MS, "closeStdin");
    finished = await withDeadline(cmd.wait(), COMMAND_TIMEOUT_MS, "wait() after closeStdin");
    if (finished.exitCode === 0) {
      pass("command exited 0 after closeStdin (EOF reached the guest)", 1);
      return;
    }
    throw new Error(`command exited ${finished.exitCode} after closeStdin, want 0`);
  });
  if (!finished) {
    // Without an exit there is no complete replay, so the two guest-side
    // assertions are not reported as failures — the exit failure above is the
    // finding, and inventing guest-observation failures here would blame the
    // route for a state that has no final output to judge.
    out("");
    return;
  }

  // THE COMPLETE REPLAY. Exit was observed; every line the guest wrote is now
  // reachable from the record. `settleOutput` reads it with finished.logs() —
  // NOT stdout(), whose outputCache pins the first body forever (command.js:189-216)
  // — and re-reads until both echoes are present or the budget is spent.
  //
  // EXIT IS OBSERVED BEFORE THE RECORD IS FULL. In detach(), the exit code is
  // recorded as soon as stream.Wait returns (handlers_command.go:423-426) and the
  // remaining buffered chunks are drained INTO the record afterwards (:427-435).
  // A /logs request that starts just after the exit can therefore still miss the
  // tail of the output — the same prefix-vs-complete problem the old interim poll
  // had, now bounded to a short window instead of the whole run. The replay is
  // CONVERGED ON instead of read once.
  const WANT = ["GOT:[hello]", "GOT2:[world]"];
  let stdout = "";
  await check("read the complete output after exit", 2, async () => {
    stdout = await settleOutput(finished, WANT);
  });

  // FACT 2, on the complete replay: did the first line reach the guest at all?
  // `GOT:[hello]` present means read #1 got the bytes; `GOT:[]` means the process
  // had no writer; neither means the echo never ran. A LATE first echo is not a
  // failure here — the command has exited, so the replay is final.
  await check("guest received the first line (GOT:[hello])", 2, async () => {
    if (stdout.includes("GOT:[hello]")) {
      pass("guest received the first line: GOT:[hello] (stdin pipe exists and delivered)", 2);
      return;
    }
    if (stdout.includes("GOT:[]")) {
      throw new Error(
        "guest printed GOT:[] — `read` returned with EMPTY input. The write was accepted by the " +
          "route but the process has no writable stdin pipe (StdinPort==0 / Terminal:false " +
          "produced no writer). This is fact-2's negative evidence, on the complete replay.",
      );
    }
    throw new Error(
      `the complete post-exit replay contains neither GOT:[hello] nor GOT:[]; stdout ` +
        `${JSON.stringify(stdout)}. The command exited, so nothing about it is still pending.`,
    );
  });

  // FACT 1, on the same complete replay: the second write landed on the exec that
  // write #1 opened, and the pipe survived between them.
  await check("guest received the second line (GOT2:[world])", 1, async () => {
    if (stdout.includes("GOT2:[world]")) {
      pass("guest received the second line: GOT2:[world] (pipe stayed open across two writes)", 1);
      return;
    }
    if (stdout.includes("GOT2:[]")) {
      throw new Error(
        "guest printed GOT2:[] — the second write was accepted but read as EMPTY. The pipe was " +
          "closed or never re-attached after write #1. This is fact-1's negative evidence.",
      );
    }
    throw new Error(
      `the complete post-exit replay has no GOT2: at all (stdout ${JSON.stringify(stdout)}). ` +
        "The second write resolved but the guest never reached its second `read`: fact-1 negative.",
    );
  });

  // ORDER, and the one assertion that fails ONLY on a genuine loss. `read line`
  // must have consumed "hello" for `GOT2` to be reached, so a complete replay has
  // GOT:[hello] strictly before GOT2:[world]. A reordered or absent first echo
  // reddens; a merely late one cannot, because the guest has exited.
  await check("both echoes are present and in order", 2, async () => {
    const first = stdout.indexOf("GOT:[hello]");
    const second = stdout.indexOf("GOT2:[world]");
    if (first !== -1 && second !== -1 && first < second) {
      pass("the complete replay holds GOT:[hello] then GOT2:[world], in that order", 2);
      return;
    }
    throw new Error(
      `echoes out of order or missing on the complete replay: GOT:[hello] at ${first}, ` +
        `GOT2:[world] at ${second}; stdout ${JSON.stringify(stdout)}`,
    );
  });

  out("");
}

// A 200 KiB single write. stdin is not argv, so MAX_ARG_STRLEN does not apply
// and this SHOULD work; if it does not, chunking/buffering is the finding.
// Below STDIN_CHUNK_BYTES (512 KiB, command.js:14), so it is one request.
async function probeLargeSingleWrite(sb) {
  const SIZE = 200 * 1024;
  out(`--- large single write: ${SIZE} bytes, counted by the guest ---`);

  const payload = "a".repeat(SIZE);
  let cmd = null;
  await check(`start a detached \`wc -c\` for ${SIZE} bytes`, 2, async () => {
    cmd = await sb.runCommand({
      cmd: "/bin/sh",
      args: ["-c", "wc -c"],
      detached: true,
      stdin: true,
      timeoutMs: COMMAND_TIMEOUT_MS,
    });
    pass(`runCommand({detached:true, stdin:true}) for wc -c`, 2, `cmdId ${cmd.cmdId}`);
  });
  if (!cmd) return;

  await check(`writeStdin accepts one ${SIZE}-byte payload`, 2, async () => {
    await withDeadline(cmd.writeStdin(payload), COMMAND_TIMEOUT_MS, "large writeStdin");
    pass(`writeStdin resolved for a ${SIZE}-byte payload (one request, under the 512 KiB chunk)`, 2);
  });

  await check(`guest wc -c reports ${SIZE}`, 2, async () => {
    await withDeadline(cmd.closeStdin(), WAIT_BUDGET_MS, "closeStdin after large write");
    const finished = await withDeadline(cmd.wait(), COMMAND_TIMEOUT_MS, "wait() after large write");
    const stdout = await finished.stdout();
    // `wc -c` with no file prints "<count>" (possibly padded with spaces).
    const match = stdout.trim().match(/^(\d+)$/);
    if (!match) {
      throw new Error(`could not parse wc -c output ${JSON.stringify(stdout)}; exit ${finished.exitCode}`);
    }
    const got = Number(match[1]);
    if (got === SIZE) {
      pass(`guest counted exactly ${SIZE} bytes (stdin is not argv; no MAX_ARG_STRLEN limit)`, 2);
      return;
    }
    if (got === 0) {
      throw new Error(
        `guest counted 0 bytes — the payload never reached the process's stdin. Accepted and ` +
          `discarded: no writable pipe, or the write was dropped. This is fact-2's negative evidence.`,
      );
    }
    throw new Error(`guest counted ${got} bytes, want ${SIZE} (short by ${SIZE - got})`);
  });
  out("");
}

// 1.5 MiB, i.e. strictly MORE than one 512 KiB chunk (command.js:14). This is
// the case that exercises the ledger: three requests, each carrying the
// cumulative offset, and the guest must see every byte exactly once. A ledger
// that double-wrote a retry would show up here as a count ABOVE the payload.
async function probeChunkedWrite(sb) {
  const SIZE = 1536 * 1024; // 1.5 MiB = 3 chunks
  out(`--- chunked write: ${SIZE} bytes (3 × 512 KiB chunks), counted by the guest ---`);

  const payload = "b".repeat(SIZE);
  let cmd = null;
  await check(`start a detached \`wc -c\` for ${SIZE} bytes`, 2, async () => {
    cmd = await sb.runCommand({
      cmd: "/bin/sh",
      args: ["-c", "wc -c"],
      detached: true,
      stdin: true,
      timeoutMs: COMMAND_TIMEOUT_MS,
    });
    pass(`runCommand({detached:true, stdin:true}) for the chunked wc -c`, 2, `cmdId ${cmd.cmdId}`);
  });
  if (!cmd) return;

  await check(`writeStdin splits ${SIZE} bytes into 3 requests`, 2, async () => {
    await withDeadline(cmd.writeStdin(payload), COMMAND_TIMEOUT_MS, "chunked writeStdin");
    pass(`writeStdin resolved for ${SIZE} bytes (${SIZE / (512 * 1024)} chunks of 512 KiB)`, 2);
  });

  await check(`guest wc -c reports exactly ${SIZE} (no double-write, no gap)`, 2, async () => {
    await withDeadline(cmd.closeStdin(), WAIT_BUDGET_MS, "closeStdin after chunked write");
    const finished = await withDeadline(cmd.wait(), COMMAND_TIMEOUT_MS, "wait() after chunked write");
    const stdout = await finished.stdout();
    const match = stdout.trim().match(/^(\d+)$/);
    if (!match) {
      throw new Error(`could not parse wc -c output ${JSON.stringify(stdout)}; exit ${finished.exitCode}`);
    }
    const got = Number(match[1]);
    if (got === SIZE) {
      pass(`guest counted exactly ${SIZE} bytes across 3 chunks (ledger neither duplicated nor dropped bytes)`, 2);
      return;
    }
    if (got > SIZE) {
      throw new Error(
        `guest counted ${got} bytes, MORE than the ${SIZE} written (excess ${got - SIZE}). ` +
          `A retry re-sent bytes the guest already had: this is the double-write the ledger exists to prevent.`,
      );
    }
    const missing = SIZE - got;
    throw new Error(
      `guest counted ${got} bytes, short by ${missing}. Either a chunk was rejected mid-stream or the ` +
        `ledger advanced past bytes the guest never took.`,
    );
  });
  out("");
}

let failure = null;
try {
  await main();
} catch (e) {
  failure = redact(`${e?.name ?? "Error"}: ${e?.message ?? e}`);
  if (e?.cause) failure += `\n  cause: ${redact(e.cause.message ?? String(e.cause))}`;
} finally {
  // Close on every exit path, including failure. A stop error must not mask
  // the original failure.
  if (sandbox) {
    try {
      await sandbox.stop();
      out("stopped the sandbox");
    } catch (e) {
      errLine(`warning: stop failed: ${e?.message ?? e}`);
    }
  }
}

if (failure !== null) {
  out(`FAILED: ${failure}`);
  process.exitCode = 1;
}

// The token must not appear in anything this program printed. `printed` holds
// every chunk written to either stream, so a leak through an error path is
// caught too.
const output = printed.join("\n");
if (AIBOXD_TOKEN.length >= 8 && output.includes(AIBOXD_TOKEN)) {
  process.stderr.write("FATAL: the aiboxd auth token appeared in this program's output\n");
  process.exit(3);
}
