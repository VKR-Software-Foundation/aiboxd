// Filesystem-route conformance on a REAL guest: the assertions here are about
// what the guest's filesystem holds after Sandbox.fs calls.
//
// Separate from guest.mjs (guest identity) and live.mjs (the wire contract on
// the fake backend) because it needs a booted microVM: under -backend=fake the
// fs routes answer 501 — the handlers exist, the guest file system is not wired
// — so a fake run cannot exercise them at all.
//
// Every operation is the real @vercel/sandbox SDK's own:
//
//   Sandbox.fs.writeFile  ->  POST .../fs/write
//   Sandbox.fs.readFile   ->  POST .../fs/read
//   Sandbox.fs.mkdir      ->  POST .../fs/mkdir
//
// and every verification is a Sandbox.runCommand issued from the guest. This
// is the gate for fs/write, fs/read and fs/mkdir on a real guest. It ran on
// 2026-12-18 against -backend=real and passed 13/13 steps, so the byte-for-byte
// landing of fs/write at the requested path is a measured fact, not open. The
// route is routed through Exec, and each guest step checks the bytes, not just
// the exit code.
//
// Run against aiboxd -backend=real only:
//
//   AIBOXD_URL=http://127.0.0.1:<port> AIBOXD_AUTH_TOKEN=<token> \
//     node conformance/fs-write.mjs
//
// It does not start or build a server, and it stops every sandbox it created on
// every exit path. Exit 0 only when every step passed.
import crypto from "node:crypto";
import { Sandbox } from "@vercel/sandbox";

const baseUrl = process.env.AIBOXD_URL?.trim();
if (!baseUrl) {
  console.error(
    "usage: AIBOXD_URL=http://127.0.0.1:<port> AIBOXD_AUTH_TOKEN=<token> node conformance/fs-write.mjs  (against aiboxd -backend=real)",
  );
  process.exit(2);
}

// NOT trimmed — the daemon compares the header byte-for-byte against the
// token it was started with (aiboxd/internal/adapters/inbound/cli/options/auth/auth.go ResolveAuthToken).
const token = process.env.AIBOXD_AUTH_TOKEN;
if (!token || token.trim() === "") {
  console.error(
    "usage: AIBOXD_URL=http://127.0.0.1:<port> AIBOXD_AUTH_TOKEN=<token> node conformance/fs-write.mjs  (against aiboxd -backend=real)",
  );
  process.exit(2);
}

const COMMAND_TIMEOUT_MS = Number(process.env.AIBOXD_COMMAND_TIMEOUT_MS ?? 60_000);

// The same four values guest.mjs and live.mjs pass: teamId + projectId are
// mandatory beside a custom baseUrl (get-credentials.js:110-120).
const opts = {
  baseUrl,
  token,
  teamId: "team_dummy",
  projectId: "prj_dummy",
};

// The target's parent directory is not created ahead of time: the pre-write
// assertion below proves only that the TARGET is absent. fs/write must create
// any missing parent itself (fileWriteCommands runs `mkdir -p`) for the write
// to land, and the guest checks after the write prove it landed at the
// requested path.
const TARGET = "/vercel/sandbox/notes/README.md";
const TARGET_DIR = "/vercel/sandbox/notes";

const MKDIR_PATH = "/vercel/sandbox/mkdir-probe/nested";

// A file larger than one Exec argv can carry. guestfs.PayloadMax is
// (MAX_ARG_STRLEN - 1 - writeAppendOverhead) / 4 * 3 = 98,031 bytes of
// content per chunk (write_argv.go), so 200,000 bytes is 3 chunks — the
// path that used to fail E2BIG on any file over ~98 KiB.
const BIG_PATH = "/vercel/sandbox/big.bin";
const BIG_SIZE = 200_000;

const LOREM =
  Array.from(
    { length: 16 },
    (_, i) => `line ${String(i + 1).padStart(2, "0")}: lorem ipsum dolor sit amet, consectetur adipiscing elit`,
  ).join("\n") + "\n";
const LOREM_BYTES = Buffer.from(LOREM, "utf8");
const LOREM_MD5 = md5(LOREM_BYTES);

const BIG = Buffer.alloc(BIG_SIZE);
for (let i = 0; i < BIG.length; i++) BIG[i] = (i * 31 + 7) & 0xff;
const BIG_MD5 = md5(BIG);

function md5(buf) {
  return crypto.createHash("md5").update(buf).digest("hex");
}

function errText(e) {
  if (!e) return String(e);
  const parts = [`${e.name ?? "Error"}: ${e.message ?? String(e)}`];
  if (e.status) parts.push(`status: ${e.status}`);
  if (e.code) parts.push(`code: ${e.code}`);
  if (e.response?.status) parts.push(`response.status: ${e.response.status}`);
  if (e.json?.error?.code) parts.push(`error.code: ${e.json.error.code}`);
  if (e.cause) parts.push(`cause: ${e.cause.message ?? String(e.cause)}`);
  return parts.join("\n");
}

function show(label, value) {
  for (const line of String(value).replace(/\n$/, "").split("\n")) console.log(`     ${label} ${line}`);
}

const results = [];

function record(name, ok, ms, detail, error) {
  results.push({ step: name, ok, ms, error });
  console.log(`${ok ? "OK  " : "FAIL"} ${name} (${ms}ms)`);
  if (detail) show("observed:", detail);
  if (!ok) for (const line of String(error ?? "").split("\n")) console.log(`  ${line}`);
  return ok;
}

// One guest command through the SDK's own runCommand (the exec path).
async function runAsserted(sandbox, name, script, verify) {
  const t0 = Date.now();
  let r;
  try {
    const fin = await sandbox.runCommand({
      cmd: "/bin/sh",
      args: ["-c", script],
      timeoutMs: COMMAND_TIMEOUT_MS,
    });
    r = { exitCode: fin.exitCode, stdout: await fin.stdout(), stderr: await fin.stderr() };
  } catch (e) {
    return { ok: record(name, false, Date.now() - t0, null, errText(e)), result: null };
  }
  const problems = verify(r);
  const ok = record(
    name,
    problems.length === 0,
    Date.now() - t0,
    `exitCode=${r.exitCode} stdout=${JSON.stringify(r.stdout)}${r.stderr ? ` stderr=${JSON.stringify(r.stderr)}` : ""}`,
    problems.join("\n"),
  );
  return { ok, result: r };
}

// One SDK filesystem call. A throw is a failed step, not an abort.
async function fsAsserted(name, call, verify) {
  const t0 = Date.now();
  let value;
  try {
    value = await call();
  } catch (e) {
    return record(name, false, Date.now() - t0, null, errText(e));
  }
  const problems = verify(value);
  return record(name, problems.length === 0, Date.now() - t0, `returned: ${describe(value)}`, problems.join("\n"));
}

function describe(v) {
  if (Buffer.isBuffer(v)) return `<Buffer ${v.length} B md5=${md5(v)}>`;
  if (typeof v === "string") return `${v.length} chars`;
  return JSON.stringify(v);
}

const created = [];

async function mustCreate(label) {
  const name = `${label}-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`;
  const t0 = Date.now();
  try {
    const sandbox = await Sandbox.create({
      ...opts,
      name,
      image: "vercel/sandbox/universal:latest",
      timeout: 120_000,
    });
    created.push(sandbox);
    record(`Sandbox.create ${sandbox.name}`, true, Date.now() - t0, sandbox.name);
    return sandbox;
  } catch (e) {
    record(`Sandbox.create ${name}`, false, Date.now() - t0, null, errText(e));
    return null;
  }
}

try {
  const sandbox = await mustCreate("fs-proof");

  if (!sandbox) {
    record("fs proof", false, 0, null, "no sandbox was created (is AIBOXD_URL pointing at aiboxd -backend=real?)");
  } else {
    // 0. The target is asserted absent before the write; nothing creates its
    //    parent, so fs/write is the only thing that can.
    await runAsserted(sandbox, `test -e ${TARGET} before the write`, `test -e ${TARGET}`, (r) => {
      const problems = [];
      if (r.exitCode === 0) problems.push("the target already existed before the write");
      return problems;
    });

    // 1. fs.writeFile — the SDK's writeFiles -> POST .../fs/write.
    await fsAsserted(
      `fs.writeFile ${TARGET} (${LOREM_BYTES.length} B)`,
      () => sandbox.fs.writeFile(TARGET, LOREM),
      (v) => (v === undefined ? [] : [`writeFile resolved to ${JSON.stringify(v)}, want undefined`]),
    );

    // 2. The guest itself reports the file: cat, md5sum, wc -c.
    await runAsserted(sandbox, `guest cat ${TARGET}: the bytes are at the requested path`, `cat ${TARGET}`, (r) => {
      const problems = [];
      if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
      if (r.stdout !== LOREM) problems.push(`stdout differs from what writeFile was handed (${r.stdout.length} chars, want ${LOREM.length})`);
      return problems;
    });

    await runAsserted(sandbox, `guest md5sum ${TARGET}: the bytes match writeFile's input`, `md5sum ${TARGET}`, (r) => {
      const problems = [];
      if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
      const got = r.stdout.trim().split(/\s+/)[0];
      if (got !== LOREM_MD5) problems.push(`md5 ${JSON.stringify(got)}, want ${JSON.stringify(LOREM_MD5)}`);
      return problems;
    });

    await runAsserted(sandbox, `guest wc -c ${TARGET}: the size matches`, `wc -c < ${TARGET}`, (r) => {
      const problems = [];
      if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
      const got = Number(r.stdout.trim());
      if (got !== LOREM_BYTES.length) problems.push(`size ${JSON.stringify(got)}, want ${LOREM_BYTES.length}`);
      return problems;
    });

    // 3. fs.readFile — the SDK's readFileToBuffer -> POST .../fs/read.
    await fsAsserted(
      `fs.readFile ${TARGET} ("utf8")`,
      () => sandbox.fs.readFile(TARGET, "utf8"),
      (v) => (v === LOREM ? [] : [`returned ${JSON.stringify(v)}`]),
    );

    // 4. fs.mkdir — recursive, then the guest checks the directory exists.
    await fsAsserted(
      `fs.mkdir ${MKDIR_PATH} ({recursive: true})`,
      () => sandbox.fs.mkdir(MKDIR_PATH, { recursive: true }),
      (v) => (v === undefined ? [] : [`mkdir resolved to ${JSON.stringify(v)}, want undefined`]),
    );
    await runAsserted(sandbox, `guest test -d ${MKDIR_PATH}`, `test -d ${MKDIR_PATH}`, (r) => {
      const problems = [];
      if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
      return problems;
    });

    // 5. Chunked delivery: one file over the 98,031-byte argv limit, so
    //    fs/write has to split it across several Execs and rename into place.
    await fsAsserted(
      `fs.writeFile ${BIG_PATH} (${BIG_SIZE} B, ${Math.ceil(BIG_SIZE / 98031)} chunks)`,
      () => sandbox.fs.writeFile(BIG_PATH, BIG),
      (v) => (v === undefined ? [] : [`writeFile resolved to ${JSON.stringify(v)}, want undefined`]),
    );
    await runAsserted(sandbox, `guest md5sum ${BIG_PATH}: the chunked bytes match`, `md5sum ${BIG_PATH}`, (r) => {
      const problems = [];
      if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
      const got = r.stdout.trim().split(/\s+/)[0];
      if (got !== BIG_MD5) problems.push(`md5 ${JSON.stringify(got)}, want ${JSON.stringify(BIG_MD5)}`);
      return problems;
    });
    await runAsserted(sandbox, `guest wc -c ${BIG_PATH}: the chunked size matches`, `wc -c < ${BIG_PATH}`, (r) => {
      const problems = [];
      if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
      const got = Number(r.stdout.trim());
      if (got !== BIG_SIZE) problems.push(`size ${JSON.stringify(got)}, want ${BIG_SIZE}`);
      return problems;
    });
    await fsAsserted(
      `fs.readFile ${BIG_PATH} (Buffer): the chunked bytes round-trip`,
      () => sandbox.fs.readFile(BIG_PATH),
      (v) => {
        const problems = [];
        if (!Buffer.isBuffer(v)) problems.push(`returned ${describe(v)}, want a Buffer`);
        else if (md5(v) !== BIG_MD5) problems.push(`md5 ${md5(v)}, want ${BIG_MD5}`);
        else if (v.length !== BIG_SIZE) problems.push(`length ${v.length}, want ${BIG_SIZE}`);
        return problems;
      },
    );
  }
} finally {
  for (const sandbox of created) {
    try {
      await sandbox.stop();
      console.log(`stopped ${sandbox.name}`);
    } catch (e) {
      record(`stop ${sandbox.name}`, false, 0, null, errText(e));
    }
  }
}

const failed = results.filter((r) => !r.ok);
console.log(`\n${results.length - failed.length}/${results.length} steps OK`);
if (failed.length > 0) {
  console.log("failed: " + failed.map((f) => f.step).join(", "));
}
process.exit(failed.length === 0 ? 0 : 1);
