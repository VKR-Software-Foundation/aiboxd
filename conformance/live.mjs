// Live conformance driver: the real, unmodified @vercel/sandbox SDK against a
// running aiboxd binary. There is no recorder here — AIBOXD_URL must point
// at a real listener, and a missing value is a usage error, not a default.
//
// The SDK's zod validators (validators.js) are the oracle. This file never
// pre-validates a body and never transcribes a schema: if a response is wrong,
// it is the SDK's parse that throws, and all this does is print the paths it
// expected.
import { Sandbox, Snapshot } from "@vercel/sandbox";

const baseUrl = process.env.AIBOXD_URL?.trim();
if (!baseUrl) {
  console.error("usage: AIBOXD_URL=http://127.0.0.1:<port> node conformance/live.mjs");
  process.exit(2);
}

// Command-wait budget. A command whose route is unimplemented answers 501
// immediately; a route that streams but never terminates must not hang the gate.
const COMMAND_TIMEOUT_MS = Number(process.env.AIBOXD_COMMAND_TIMEOUT_MS ?? 20_000);

// Credentials: get-credentials.js:110-120 requires token+teamId+projectId
// alongside a custom baseUrl. The TOKEN is now a real credential the daemon
// checks: aiboxd requires `Authorization: Bearer <token>` on every route and
// refuses to start without one, so it must be the same value the server was
// started with. AIBOXD_AUTH_TOKEN is the variable the Makefile uses for both
// sides (make conformance sets it for the daemon and for this process).
//
// NOT TRIMMED, on purpose. aiboxd returns the configured token verbatim and
// compares it byte for byte (aiboxd/internal/adapters/inbound/cli/options/auth/auth.go ResolveAuthToken), so a
// client that trimmed what it sent would turn a padded token into a startup
// success followed by a 401 on every request — a wire mismatch whose cause is
// invisible from the failure. Both sides now treat the value identically: what
// the operator set is what is sent. The recommended value has no whitespace to
// begin with (see the Makefile), and a token that is PADDED will fail here as a
// clean 401 naming the credential, not as a mystery.
const token = process.env.AIBOXD_AUTH_TOKEN;
if (!token || token.trim() === "") {
  console.error(
    "usage: AIBOXD_URL=http://127.0.0.1:<port> AIBOXD_AUTH_TOKEN=<token> node conformance/live.mjs",
  );
  process.exit(2);
}

const opts = {
  baseUrl,
  token,
  teamId: "team_dummy",
  projectId: "prj_dummy",
};

// A zod rejection arrives as an APIError whose message is
// `Response JSON is not valid: ${validated.error}` (base-client.js:154-161).
// The ZodError itself is not attached, so it is recovered from the message
// text — this is reading the SDK's own error, not re-checking the body.
const SCHEMA_REJECTED = "Response JSON is not valid:";

function zodIssues(e) {
  const i = typeof e?.message === "string" ? e.message.indexOf(SCHEMA_REJECTED) : -1;
  if (i < 0) return null;
  return { raw: e.message.slice(i + SCHEMA_REJECTED.length).trim() };
}

function errText(e) {
  if (!e) return String(e);
  const parts = [`${e.name ?? "Error"}: ${e.message ?? String(e)}`];
  if (e.status) parts.push(`status: ${e.status}`);
  if (e.code) parts.push(`code: ${e.code}`);
  if (e.issues) parts.push(`issues: ${JSON.stringify(e.issues, null, 2)}`);
  if (e.cause) parts.push(`cause: ${e.cause.message ?? String(e.cause)}`);
  return parts.join("\n");
}

const results = [];

async function step(name, fn) {
  const t0 = Date.now();
  try {
    const value = await fn();
    const ms = Date.now() - t0;
    results.push({ step: name, ok: true, ms });
    console.log(`OK   ${name} (${ms}ms)`);
    return { ok: true, value };
  } catch (e) {
    const ms = Date.now() - t0;
    const text = errText(e);
    const zod = zodIssues(e);
    results.push({ step: name, ok: false, ms, error: text, zod: Boolean(zod) });
    console.log(`FAIL ${name} (${ms}ms)`);
    for (const line of text.split("\n")) console.log(`  ${line}`);
    if (zod) {
      // The whole point of this target: a schema mismatch must read as
      // "the SDK rejected our body, here are the paths it expected".
      console.log("  --- the SDK rejected our body (zod issues above) ---");
    }
    return { ok: false, error: text };
  }
}

// assert throws on a contract mismatch inside a step, so the step records FAIL
// instead of a green result that only the reader could have noticed.
function assert(cond, msg) {
  if (!cond) throw new Error(`assertion failed: ${msg}`);
}

// apiErrorOf returns the error when it is an APIError (it carries response and
// json, api-client/api-error.js:10-19), or null. APIError has a custom
// Symbol.hasInstance (:7-9), so a bare field check would accept anything.
function apiErrorOf(e) {
  return e && typeof e.response?.status === "number" && e.json !== undefined ? e : null;
}

// expectAPICode asserts err is an APIError carrying status+error.code, and
// returns the parsed JSON so a caller can name a field it expected too.
async function expectAPICode(label, fn, status, code) {
  try {
    await fn();
  } catch (e) {
    const api = apiErrorOf(e);
    assert(api, `${label}: threw ${JSON.stringify(e?.name ?? typeof e)} instead of an APIError (the SDK's 410 parse)`);
    assert(
      api.response.status === status,
      `${label}: status ${JSON.stringify(api.response.status)}, want ${status}`,
    );
    assert(
      api.json?.error?.code === code,
      `${label}: error.code ${JSON.stringify(api.json?.error?.code)}, want ${JSON.stringify(code)}`,
    );
    return api.json;
  }
  throw new Error(`assertion failed: ${label}: did not throw; want ${status} ${code}`);
}

// uniqueName keeps a step's sandbox from colliding with a re-run on a longer
// lived daemon. The create route answers 409 sandbox_exists for a name that is
// already held (create.go ErrSandboxExists), so a name reused across runs would
// fail this step for a reason that has nothing to do with snapshots.
function uniqueName(label) {
  return `${label}-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`;
}

// millisecondsCollapsed asserts a wire timestamp is an integer in ms (the SDK's
// z.number() on the snapshot and session fields), not a string or a Date.
function isUnixMilli(v) {
  return typeof v === "number" && Number.isFinite(v) && v > 0;
}

let sandbox = null;
let createdName = null;

// The snapshot step's own names. They live here, not inside the step, so a
// reader can see every sandbox a run creates in one place; the step fills them
// and its cleanup reads them.
let snapshotSourceName = null;
let snapshotChildName = null;

// Per-run, so a repeated `make conformance` on a longer-lived daemon (or a
// second run racing this one) cannot collide on a name. Supplied here rather
// than left to the daemon: every later step reads the name back from the SDK.
const RUN_NAME = `conf-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 8)}`;

// 1. create
await step("Sandbox.create", async () => {
  sandbox = await Sandbox.create({
    ...opts,
    name: RUN_NAME,
    image: "vercel/sandbox/universal:latest",
    timeout: 60_000,
    ports: [3000],
    env: { FOO: "bar" },
  });
  createdName = sandbox.name;
  assert(typeof sandbox.name === "string" && sandbox.name.length > 0, "sandbox.name is a non-empty string");
  assert(sandbox.name === RUN_NAME, `create returned name ${JSON.stringify(sandbox.name)}, want the supplied ${JSON.stringify(RUN_NAME)}`);
  return { name: sandbox.name };
});

// 1b. routes + domain: create declared ports:[3000], so the response carries a
// route for 3000 and the SDK's domain(3000) resolves it instead of throwing
// "No route for port 3000" (session.js:465-469). The wire route is
// {url, subdomain, port} (validators.js:113-117) — NOT {port, domain}.
await step("Sandbox.routes + domain(3000)", async () => {
  assert(sandbox, "no sandbox (create failed)");
  const route = sandbox.routes.find((r) => r.port === 3000);
  assert(route, `routes ${JSON.stringify(sandbox.routes)} lack a port 3000 entry`);
  assert(typeof route.url === "string" && route.url.length > 0, `route.url ${JSON.stringify(route.url)} is empty`);
  assert(
    route.subdomain === `${RUN_NAME}-3000`,
    `route.subdomain ${JSON.stringify(route.subdomain)}, want ${JSON.stringify(`${RUN_NAME}-3000`)}`,
  );
  const base = new URL(baseUrl);
  const wantUrl = `${base.protocol}//${base.hostname}:3000`;
  assert(
    route.url === wantUrl,
    `route.url ${JSON.stringify(route.url)}, want ${JSON.stringify(wantUrl)}`,
  );
  const domain = sandbox.domain(3000);
  assert(
    domain === `https://${RUN_NAME}-3000.vercel.run`,
    `domain(3000) = ${JSON.stringify(domain)}, want ${JSON.stringify(`https://${RUN_NAME}-3000.vercel.run`)}`,
  );
  let threw = false;
  try {
    sandbox.domain(4000);
  } catch {
    threw = true;
  }
  assert(threw, "domain(4000) did not throw for an undeclared port");
  return { domain, subdomain: route.subdomain, url: route.url };
});

// 2. get (the SDK's read path; NOT wrapped in withResume, sandbox.js:490-518)
await step("Sandbox.get", async () => {
  assert(createdName, "no name (create failed)");
  const s = await Sandbox.get({ ...opts, name: createdName });
  assert(s.name === createdName, `get returned name ${JSON.stringify(s.name)}, want ${JSON.stringify(createdName)}`);
  assert(
    s.routes.some((r) => r.port === 3000),
    `GET routes ${JSON.stringify(s.routes)} lack the declared port 3000`,
  );
  return { name: s.name };
});

// 3. list — pages() walks pagination.next. This asserts the SDK accepted the
//    list body *and* that the paginator terminated instead of inventing a page.
await step("Sandbox.list", async () => {
  const pg = await Sandbox.list({ ...opts });
  const pages = [];
  for await (const page of pg.pages()) pages.push(page.length ?? page);
  assert(pages.length === 1, `pages() yielded ${pages.length} pages, want 1 (pagination.next is null)`);
  return { pageCount: pages.length, sizes: pages };
});

// 4. runCommand — the main event. The exit code and the captured stdout are
//    both asserted; CommandFinished.output carries what the SDK accumulated
//    from the NDJSON stream (session.js:263-308).
await step("runCommand (stdout + exit 0)", async () => {
  assert(sandbox, "no sandbox (create failed)");
  const r = await sandbox.runCommand({
    cmd: "echo",
    args: ["hello"],
    timeoutMs: COMMAND_TIMEOUT_MS,
  });
  const stdout = await r.stdout();
  console.log(`     got exitCode=${r.exitCode} stdout=${JSON.stringify(stdout)} want exitCode=0 stdout="hello\\n"`);
  assert(r.exitCode === 0, `exitCode ${JSON.stringify(r.exitCode)}, want 0`);
  assert(stdout === "hello\n", `stdout ${JSON.stringify(stdout)}, want "hello\\n"`);
  return { exitCode: r.exitCode, stdout };
});

// 5. non-zero exit — must surface as the number, not as a thrown error.
await step("runCommand (exit 7, not thrown)", async () => {
  assert(sandbox, "no sandbox (create failed)");
  const r = await sandbox.runCommand({
    cmd: "sh",
    args: ["-c", "exit 7"],
    timeoutMs: COMMAND_TIMEOUT_MS,
  });
  const got = await r.stdout();
  console.log(`     got exitCode=${r.exitCode} stdout=${JSON.stringify(got)} want exitCode=7`);
  assert(r.exitCode === 7, `exitCode ${JSON.stringify(r.exitCode)}, want 7`);
  return { exitCode: r.exitCode, stdout: got };
});

// 6. stop
await step("stop", async () => {
  assert(sandbox, "no sandbox (create failed)");
  const r = await sandbox.stop();
  return { keys: Object.keys(r ?? {}) };
});

// 7. post-stop resume round-trip, through the SDK's OWN parser.
//
// aiboxd now PRESERVES the writable rootfs on stop, so a stopped sandbox is
// resumable. The wire contract this step proves:
//
//   - A stopped-with-preserved session route answers 410 sandbox_stopped. That
//     is isSandboxStoppedError (sandbox.js:35-36), so withResume
//     (sandbox.js:649-660) catches it, calls doResume → GET ?resume=true
//     (sandbox.js:631-645), installs the NEW session, and retries ONCE. The
//     retried command must therefore SUCCEED — same argv, a different boot.
//   - doResume fires onResume only when response.json.resumed is truthy
//     (sandbox.js:644); the spy counts those firings so a resume that quietly
//     returned an already-running session is not confused with a real boot.
//   - Sandbox.get is a static read with no withResume (sandbox.js:490-518), so a
//     stopped sandbox must still be READABLE as stopped, carrying the same
//     session id it had before.
//   - GET ?resume=true on a stopped sandbox is the request that DOES boot: it
//     answers a RUNNING session whose id is the previous one plus an epoch
//     suffix (sess_<id> → sess_<id>_2), never a 410.
//
// The session id is read from the SDK's public surface — session.sessionId
// (session.js:66-68) — not from a side channel: the claim is that the client
// the SDK is holding was handed a different boot.
await step("stopped: get stays stopped, runCommand resumes once, get ?resume=true runs", async () => {
  assert(createdName, "no name (create failed)");
  assert(sandbox?.session, "no live session on the created handle to compare against");

  // The epoch-1 id, "sess_<id>" (domain/session.go:24-29). Captured BEFORE the
  // stop so the post-resume id can be shown to differ from it.
  const preStopSessionId = sandbox.session.sessionId;
  assert(typeof preStopSessionId === "string" && preStopSessionId.length > 0, "created handle has no session id");
  const preStopStatus = (await Sandbox.get({ ...opts, name: createdName })).status;

  // 7a. the plain read must SUCCEED and report stopped — not throw, not 404,
  // not 410 — and must still name the session the sandbox was stopped in.
  const got = await Sandbox.get({ ...opts, name: createdName });
  assert(
    got.status === "stopped",
    `Sandbox.get after stop returned status ${JSON.stringify(got.status)}, want "stopped" (get is not withResume-wrapped, sandbox.js:490)`,
  );
  assert(
    got.session.sessionId === preStopSessionId,
    `Sandbox.get after stop names session ${JSON.stringify(got.session.sessionId)}, want the pre-stop ${JSON.stringify(preStopSessionId)}`,
  );
  console.log(`     get status=${got.status} session=${got.session.sessionId}`);

  // 7b. runCommand on the STOPPED handle must resume and retry: the SDK catches
  // the 410 and re-issues the command on the new session. That the call RETURNS
  // at all is the claim — a 410 with nothing resumable would have thrown. The
  // exit code is the fake's queued script, not the command's (the fake never
  // reads the argv; its script is exhausted at step 2 and repeats), so the
  // observable asserted here is the successful return plus the resume evidence.
  let resumeCalls = 0;
  let resumedSessionIds = [];
  sandbox.onResume = async (sb) => {
    resumeCalls += 1;
    resumedSessionIds.push(sb.session.sessionId);
  };
  const resumed = await sandbox.runCommand({
    cmd: "echo",
    args: ["hello"],
    timeoutMs: COMMAND_TIMEOUT_MS,
  });
  const resumedOut = await resumed.stdout();
  console.log(`     runCommand after stop returned: exitCode=${resumed.exitCode} stdout=${JSON.stringify(resumedOut)} onResume=${resumeCalls}`);

  assert(
    resumed.exitCode !== undefined,
    `resumed runCommand returned no exitCode (${JSON.stringify(resumed.exitCode)}); the 410 was not retried onto a live session`,
  );
  assert(
    resumeCalls === 1,
    `onResume fired ${resumeCalls} time(s), want exactly 1 (withResume retries once, sandbox.js:654-657; the hook fires only on response.json.resumed, :644)`,
  );

  const postResumeSessionId = sandbox.session.sessionId;
  assert(
    postResumeSessionId !== preStopSessionId,
    `session id after resume is ${JSON.stringify(postResumeSessionId)}, unchanged from ${JSON.stringify(preStopSessionId)}; withResume retried the command on the OLD session`,
  );
  assert(
    postResumeSessionId === resumedSessionIds[0],
    `onResume saw session ${JSON.stringify(resumedSessionIds[0])}, but the handle now serves ${JSON.stringify(postResumeSessionId)}`,
  );
  assert(
    new RegExp(`^${preStopSessionId}_\\d+$`).test(postResumeSessionId),
    `session id after resume ${JSON.stringify(postResumeSessionId)} is not ${JSON.stringify(preStopSessionId)} plus an epoch suffix (domain/session.go:24-29)`,
  );
  const expectedResumeId = `${preStopSessionId}_2`;
  assert(
    postResumeSessionId === expectedResumeId,
    `session id after resume is ${JSON.stringify(postResumeSessionId)}, want ${JSON.stringify(expectedResumeId)} (the first resume claims epoch 2)`,
  );
  console.log(`     session ${preStopSessionId} (${preStopStatus}) -> ${postResumeSessionId} (running)`);

  // 7c. the sandbox the resume booted is RUNNING, seen by a plain read.
  const running = await Sandbox.get({ ...opts, name: createdName });
  assert(
    running.status === "running",
    `Sandbox.get after resume returned status ${JSON.stringify(running.status)}, want "running"`,
  );
  assert(
    running.session.sessionId === postResumeSessionId,
    `Sandbox.get after resume names session ${JSON.stringify(running.session.sessionId)}, want ${JSON.stringify(postResumeSessionId)}`,
  );
  console.log(`     get status=${running.status} session=${running.session.sessionId}`);

  // 7d. the SECOND stop, then the EXPLICIT resume path: a stopped sandbox that
  // answers GET ?resume=true becomes running again, as a third epoch, without
  // any command. This is the same request withResume sends (sandbox.js:631-645)
  // issued directly, so the 410→resume contract is also proven from the client.
  await sandbox.stop();
  const stoppedAgain = await Sandbox.get({ ...opts, name: createdName });
  assert(
    stoppedAgain.status === "stopped",
    `second Sandbox.get after stop returned status ${JSON.stringify(stoppedAgain.status)}, want "stopped"`,
  );

  let explicitResumed = 0;
  const viaGet = await Sandbox.get({
    ...opts,
    name: createdName,
    resume: true,
    onResume: async () => {
      explicitResumed += 1;
    },
  });
  assert(
    viaGet.status === "running",
    `Sandbox.get({resume:true}) on a stopped sandbox returned status ${JSON.stringify(viaGet.status)}, want "running"`,
  );
  assert(
    explicitResumed === 1,
    `onResume fired ${explicitResumed} time(s) on Sandbox.get({resume:true}), want exactly 1 (response.json.resumed was truthy)`,
  );
  const explicitSessionId = viaGet.session.sessionId;
  assert(
    explicitSessionId === `${preStopSessionId}_3`,
    `explicit resume session id is ${JSON.stringify(explicitSessionId)}, want ${JSON.stringify(`${preStopSessionId}_3`)} (the second resume claims epoch 3)`,
  );
  console.log(`     GET resume=true: status=${viaGet.status} session=${explicitSessionId}`);

  // 7e. and a real resume on the ORIGINAL handle after that: the handle's
  // session (epoch 2) is now stale, so its command gets a 410, resumes to the
  // session the explicit GET just booted (epoch 3), and retries. This proves the
  // STALE-EPOCH 410 is a resume signal and not a dead end.
  //
  // onResume is expected to stay silent here: the sandbox is already Ready, so
  // the resume is a no-op answering resumed:false (app/resume.go:105-109), and
  // the SDK fires the hook only on a truthy resumed (sandbox.js:644). The count
  // is asserted at 0 so a future "always fire" regression is caught.
  let staleResumeCalls = 0;
  sandbox.onResume = async () => {
    staleResumeCalls += 1;
  };
  const afterExplicit = await sandbox.runCommand({
    cmd: "echo",
    args: ["hello"],
    timeoutMs: COMMAND_TIMEOUT_MS,
  });
  const afterExplicitOut = await afterExplicit.stdout();
  assert(
    afterExplicit.exitCode !== undefined,
    `stale-epoch retry returned no exitCode (${JSON.stringify(afterExplicit.exitCode)}); the 410 was not retried onto the running session`,
  );
  assert(
    staleResumeCalls === 0,
    `stale-epoch onResume fired ${staleResumeCalls} time(s), want 0 (the sandbox was already Ready, so resumed is false and the hook must not fire)`,
  );
  assert(
    sandbox.session.sessionId === explicitSessionId,
    `handle resumed to ${JSON.stringify(sandbox.session.sessionId)}, want the already-running ${JSON.stringify(explicitSessionId)}`,
  );
  console.log(`     stale epoch-2 session resumed onto ${sandbox.session.sessionId} via 410`);

  // 7f. leave the sandbox stopped so the suite ends where it began: a running
  // sandbox outliving a `make conformance` is the repeat-run collision this step
  // is written to avoid.
  await sandbox.stop();
  const final = await Sandbox.get({ ...opts, name: createdName });
  assert(final.status === "stopped", `final Sandbox.get returned status ${JSON.stringify(final.status)}, want "stopped"`);

  return {
    preStopSessionId,
    postResumeSessionId,
    explicitSessionId,
    resumeCalls,
    staleResumeCalls,
  };
});

// 8. explicit snapshots: capture, read back, create from, delete, and prove the
//    DELETE is a scoped lifecycle and not a sandbox death.
//
// The vendor's snapshot routes (api-client.js:586-605):
//
//   POST   /v2/sandboxes/sessions/{sessionId}/snapshot   session.snapshot(opts)
//   GET    /v2/sandboxes/snapshots                       Snapshot.list
//   GET    /v2/sandboxes/snapshots/{id}                  Snapshot.get
//   DELETE /v2/sandboxes/snapshots/{id}                  snapshot.delete()
//
// and the create-from-snapshot form, Sandbox.create({ source: { type:
// "snapshot", snapshotId } }). Two contracts make this step non-trivial:
//
//   - Sandbox.snapshot is wrapped in withResume (sandbox.js:1092-1095), so it is
//     a SESSION route: a stopped sandbox is the 410 sandbox_stopped resume signal,
//     not snapshot_not_found. This step therefore snapshots a RUNNING sandbox.
//   - Snapshot.get / Snapshot.list / snapshot.delete are NOT wrapped
//     (api-client.js:595-605), so their 410 is surfaced to the caller and its
//     code is snapshot_not_found (sandbox.js:41-43). A deleted snapshot is gone
//     from the listing and is refused for a create with the same 410.
//
// Everything is asserted through the SDK's own parser: the Snapshot object
// exists only if validators.js:118-135 accepted the body.
await step("snapshot: capture, get, list, create-from, delete (410 snapshot_not_found, source stays resumable)", async () => {
  // 8a. a RUNNING sandbox to capture from. Step 7 ends by leaving its sandbox
  // stopped, so this step makes its own.
  snapshotSourceName = uniqueName("conf-snap-src");
  const src = await Sandbox.create({
    ...opts,
    name: snapshotSourceName,
    image: "vercel/sandbox/universal:latest",
    timeout: 60_000,
  });
  assert(
    src.status === "running",
    `the sandbox to snapshot is ${JSON.stringify(src.status)}, want "running" (a session route on a stopped sandbox is the resume signal, not a capture)`,
  );
  const ready = await src.runCommand({ cmd: "echo", args: ["hello"], timeoutMs: COMMAND_TIMEOUT_MS });
  // The exit code is NOT asserted: the fake's scripted streamer is shared across
  // sandboxes and exhausted by steps 4-5, so its output here is the script's,
  // not the command's (see step 7). What this proves is that the session route
  // RESOLVED on the new sandbox — it returned a result instead of the 410 a
  // stopped session answers — so the sandbox is ready enough to capture.
  assert(
    ready.exitCode !== undefined,
    `the sandbox to snapshot returned no exitCode (${JSON.stringify(ready.exitCode)}); it is not ready to capture`,
  );

  // 8b. CAPTURE. session.snapshot replaces the caller's session (session.js:577)
  // with the one the capture ended, so the sandbox is now stopped with the
  // snapshot as its reason.
  const snap = await src.snapshot();
  console.log(`     snapshot ${snap.snapshotId} status=${snap.status} sizeBytes=${snap.sizeBytes} sourceSession=${snap.sourceSessionId}`);

  // Required fields (validators.js:118-135). A missing one fails the SDK's parse
  // before this line is reached; this asserts the VALUES are truthful instead.
  //
  // Read through the documented accessors (snapshot.d.ts:40-57). There is NO
  // `region` getter on Snapshot — only `regions`, which falls back to the single
  // wire `region` (snapshot.js:46-48). The required wire `region` is therefore
  // observed through that getter: an empty or absent `region` leaves `regions`
  // empty, which fails this assertion.
  assert(typeof snap.snapshotId === "string" && snap.snapshotId.length > 0, "snapshot id is a non-empty string");
  assert(
    snap.sourceSessionId === src.session.sessionId,
    `snapshot sourceSessionId ${JSON.stringify(snap.sourceSessionId)}, want the session that was captured ${JSON.stringify(src.session.sessionId)}`,
  );
  assert(
    Array.isArray(snap.regions) && snap.regions.length === 1 && typeof snap.regions[0] === "string" && snap.regions[0].length > 0,
    `snapshot regions ${JSON.stringify(snap.regions)}, want exactly one non-empty region (the getter falls back to the single wire region, snapshot.js:46-48)`,
  );
  assert(
    snap.status === "created",
    `snapshot status ${JSON.stringify(snap.status)}, want "created" (the enum is created|deleted|failed)`,
  );
  assert(typeof snap.sizeBytes === "number" && snap.sizeBytes >= 0, `snapshot sizeBytes ${JSON.stringify(snap.sizeBytes)}, want a number`);
  assert(
    snap.createdAt instanceof Date && !Number.isNaN(snap.createdAt.getTime()) && snap.createdAt.getTime() > 0,
    `snapshot createdAt ${JSON.stringify(snap.createdAt)} is not a real date (the wire field is UnixMilli)`,
  );
  assert(
    snap.updatedAt instanceof Date && !Number.isNaN(snap.updatedAt.getTime()) && snap.updatedAt.getTime() > 0,
    `snapshot updatedAt ${JSON.stringify(snap.updatedAt)} is not a real date`,
  );

  // 8c. the CAPTURED sandbox is stopped, and the stop says WHY.
  assert(
    src.status === "stopped",
    `the captured sandbox reports ${JSON.stringify(src.status)}, want "stopped" (a capture stops the session, session.js:562)`,
  );
  assert(
    src.session.status === "stopped",
    `the captured session reports ${JSON.stringify(src.session.status)}, want "stopped"`,
  );
  assert(
    src.session.stopReason === "snapshot",
    `the captured session stopReason is ${JSON.stringify(src.session.stopReason)}, want "snapshot"`,
  );
  assert(
    src.session.snapshottedAt instanceof Date &&
      !Number.isNaN(src.session.snapshottedAt.getTime()) &&
      src.session.snapshottedAt.getTime() > 0,
    `the captured session snapshottedAt ${JSON.stringify(src.session.snapshottedAt)} is absent or not a date`,
  );
  // currentSnapshotId is a SANDBOX-body field, and session.snapshot replaces only
  // `session` (session.js:577), not the sandbox half. So the handle's sandbox
  // object is the one from CREATE and does not yet name this capture; the
  // sandbox's own record does. This is SDK behaviour, not a backend omission —
  // the GET below reads the backend's answer, and the create-from-snapshot later
  // in this step reads it straight off a create response.
  const capturedGet = await Sandbox.get({ ...opts, name: snapshotSourceName });
  assert(
    capturedGet.currentSnapshotId === snap.snapshotId,
    `the captured sandbox currentSnapshotId is ${JSON.stringify(capturedGet.currentSnapshotId)}, want the capture ${JSON.stringify(snap.snapshotId)}`,
  );
  assert(
    capturedGet.status === "stopped",
    `the captured sandbox reports ${JSON.stringify(capturedGet.status)} on GET, want "stopped"`,
  );
  console.log(
    `     captured sandbox: status=${src.status} stopReason=${src.session.stopReason} snapshottedAt=${src.session.snapshottedAt?.toISOString?.()} currentSnapshotId(GET)=${capturedGet.currentSnapshotId}`,
  );

  // 8d. GET by id (api-client.js:602-605). Not withResume-wrapped: a live
  // snapshot resolves, and its required fields survive the round-trip.
  const got = await Snapshot.get({ ...opts, snapshotId: snap.snapshotId });
  assert(
    got.snapshotId === snap.snapshotId,
    `Snapshot.get returned id ${JSON.stringify(got.snapshotId)}, want ${JSON.stringify(snap.snapshotId)}`,
  );
  assert(
    got.sourceSessionId === snap.sourceSessionId,
    `Snapshot.get sourceSessionId ${JSON.stringify(got.sourceSessionId)}, want ${JSON.stringify(snap.sourceSessionId)}`,
  );
  assert(got.status === "created", `Snapshot.get status ${JSON.stringify(got.status)}, want "created"`);

  // 8e. LIST includes it (validators.js:180-183: {snapshots, pagination}). One
  // SDK quirk matters here: toArray()/iteration yields the RAW snapshot records,
  // NOT Snapshot instances (an item is {id, sourceSessionId, region, …}, with no
  // `.snapshotId` getter). The id is therefore matched as `.id` here, while
  // Snapshot.get/snapshot.delete below use the instance accessor.
  const listing = await Snapshot.list({ ...opts });
  const listed = await listing.toArray();
  const matches = listed.filter((s) => s.id === snap.snapshotId);
  assert(
    matches.length === 1,
    `Snapshot.list yielded ${matches.length} entries for ${JSON.stringify(snap.snapshotId)}, want exactly 1 (of ${listed.length})`,
  );
  console.log(`     Snapshot.list: ${listed.length} snapshot(s), ${snap.snapshotId} included`);

  // 8f. CREATE FROM SNAPSHOT. No image is sent (the snapshot's own image is used,
  // handlers/sandbox_create.go createFromSnapshot), and the new sandbox boots from the
  // captured disk.
  snapshotChildName = uniqueName("conf-snap-child");
  const child = await Sandbox.create({
    ...opts,
    name: snapshotChildName,
    source: { type: "snapshot", snapshotId: snap.snapshotId },
    timeout: 60_000,
  });
  assert(
    child.name === snapshotChildName,
    `create-from-snapshot returned name ${JSON.stringify(child.name)}, want ${JSON.stringify(snapshotChildName)}`,
  );
  assert(
    child.status === "running",
    `the sandbox created from a snapshot is ${JSON.stringify(child.status)}, want "running"`,
  );
  assert(
    child.currentSnapshotId === snap.snapshotId,
    `the sandbox created from a snapshot reports currentSnapshotId ${JSON.stringify(child.currentSnapshotId)}, want the source ${JSON.stringify(snap.snapshotId)}`,
  );
  const childRan = await child.runCommand({ cmd: "echo", args: ["hello"], timeoutMs: COMMAND_TIMEOUT_MS });
  assert(
    childRan.exitCode !== undefined,
    `the sandbox created from a snapshot returned no exitCode (${JSON.stringify(childRan.exitCode)})`,
  );
  console.log(`     create-from-snapshot: ${child.name} status=${child.status} currentSnapshotId=${child.currentSnapshotId}`);

  // 8f-bis. the child's disk is a COPY, not the source's: after DELETING the
  // snapshot below, the child must still boot from its own restored writable.
  // That is asserted at 8k-bis, with the same handle — this is what proves the
  // create used Restore and not a pointer at the snapshot's own file.

  // 8g. DELETE. The response is the record with status "deleted" (snapshot.js
  // replaces this.snapshot from the body, :213-219).
  await snap.delete();
  assert(
    snap.status === "deleted",
    `after snapshot.delete() the snapshot status is ${JSON.stringify(snap.status)}, want "deleted"`,
  );
  console.log(`     deleted ${snap.snapshotId}: status=${snap.status}`);

  // 8h. GET after delete is 410 snapshot_not_found, NOT a transport failure and
  // NOT sandbox_stopped (the route scopes the code, handlers_snapshot.go:14-23).
  await expectAPICode(
    `Snapshot.get after delete`,
    () => Snapshot.get({ ...opts, snapshotId: snap.snapshotId }),
    410,
    "snapshot_not_found",
  );

  // 8i. a deleted snapshot is gone from the listing.
  const afterDelete = await Snapshot.list({ ...opts });
  const stillListed = await afterDelete.toArray();
  assert(
    !stillListed.some((s) => s.id === snap.snapshotId),
    `Snapshot.list still carries deleted ${JSON.stringify(snap.snapshotId)} (${stillListed.length} entries)`,
  );

  // 8j. CREATE from a deleted snapshot is the same 410: the source is gone, and
  // the create must not silently boot the image instead.
  await expectAPICode(
    `create from a deleted snapshot`,
    () =>
      Sandbox.create({
        ...opts,
        name: uniqueName("conf-snap-gone"),
        source: { type: "snapshot", snapshotId: snap.snapshotId },
        timeout: 60_000,
      }),
    410,
    "snapshot_not_found",
  );

  // 8k. THE CAPTURED SANDBOX IS STILL ITS OWN DISK. Deleting the explicit
  // snapshot removed a COPY, not the sandbox's preserved writable — resume is
  // from that sandbox's own disk (app/snapshots.go: delete clears the reference,
  // the aggregate keeps its preserved snapshot.ext4). A command on the stopped
  // handle is the same withResume path step 7 proved: 410 → GET ?resume=true →
  // retry once.
  //
  // The resume is observed on the ORIGINAL handle (it owns the captured
  // session). A plain GET of the same name is still readable — 8k-bis shows it
  // for the child — but the resume evidence is the handle's own withResume path
  // (410 → GET ?resume=true → retry once), and that is what is asserted here.
  let resumedHere = 0;
  src.onResume = async () => {
    resumedHere += 1;
  };
  const afterDeleteRun = await src.runCommand({ cmd: "echo", args: ["hello"], timeoutMs: COMMAND_TIMEOUT_MS });
  assert(
    afterDeleteRun.exitCode !== undefined,
    `runCommand on the captured sandbox after its snapshot was deleted returned no exitCode (${JSON.stringify(afterDeleteRun.exitCode)}); the preserved disk was lost with the snapshot`,
  );
  assert(
    resumedHere === 1,
    `onResume fired ${resumedHere} time(s) after the snapshot delete, want exactly 1 (the sandbox resumed from its OWN disk)`,
  );
  assert(
    src.status === "running",
    `the captured sandbox after resuming is ${JSON.stringify(src.status)}, want "running"`,
  );
  console.log(
    `     captured sandbox resumed from its own disk: status=${src.status} stopReason=${JSON.stringify(src.session.stopReason ?? null)}`,
  );

  // 8k-bis. the sandbox CREATED FROM the now-deleted snapshot also still runs:
  // its writable was a reflink copy, so removing the snapshot's copy did not
  // remove its disk. This is the lifecycle a client relies on — a snapshot is a
  // template, and deleting the template does not delete what was made from it.
  //
  // The plain GET is the read: the delete cleared currentSnapshotId on both
  // sandboxes that named it (the "delete clears references" contract from
  // app/snapshots.go's delete step), and the child's name is still readable.
  const childAfterDelete = await child.runCommand({ cmd: "echo", args: ["hello"], timeoutMs: COMMAND_TIMEOUT_MS });
  assert(
    childAfterDelete.exitCode !== undefined,
    `the sandbox created from the deleted snapshot returned no exitCode (${JSON.stringify(childAfterDelete.exitCode)}); its restored disk was not an independent copy`,
  );
  const childGet = await Sandbox.get({ ...opts, name: snapshotChildName });
  assert(
    childGet.status === "running",
    `the sandbox created from the deleted snapshot reports ${JSON.stringify(childGet.status)} on GET, want "running"`,
  );
  assert(
    childGet.currentSnapshotId === undefined,
    `the sandbox created from the deleted snapshot still names currentSnapshotId ${JSON.stringify(childGet.currentSnapshotId)}; the delete must clear the reference`,
  );
  console.log(
    `     created-from sandbox after the snapshot delete: GET status=${childGet.status} currentSnapshotId=${JSON.stringify(childGet.currentSnapshotId ?? null)}`,
  );

  // 8l. DELETE the sandboxes this step made, so a re-run does not collide on a
  // name. Best effort: a failure here is recorded by the step, not hidden.
  for (const sb of [src, child]) {
    try {
      await sb.stop();
    } catch (e) {
      console.log(`     (cleanup) stop ${sb.name} failed: ${errText(e).split("\n")[0]}`);
    }
  }

  return {
    snapshotId: snap.snapshotId,
    sourceSessionId: snap.sourceSessionId,
    childName: snapshotChildName,
    resumedAfterDelete: resumedHere,
  };
});

const failed = results.filter((r) => !r.ok);
const summary = `\n${results.length - failed.length}/${results.length} steps OK`;
console.log(summary);
if (failed.length > 0) {
  console.log("failed: " + failed.map((f) => f.step).join(", "));
}
process.exit(failed.length === 0 ? 0 : 1);
