// Negative experiments: prove the SDK's exact expectations by violating them.
// Each case runs against its own ephemeral recorder/fixture and records the
// verbatim SDK error. Output: negatives.jsonl
import { Sandbox } from "@vercel/sandbox";
import http from "node:http";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { createWriteStream } from "node:fs";
import { pickResponse } from "./recorder.mjs";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const out = createWriteStream(path.join(HERE, "negatives.jsonl"), { flags: "w" });

const ROLE = (exitCode, startedAt = 1700000000000) => ({
  command: {
    id: "cmd_golden",
    name: "echo",
    args: ["hello"],
    cwd: "/vercel/sandbox",
    sessionId: "sess_golden",
    exitCode,
    startedAt,
  },
});
const LOG = { stream: "stdout", data: "hello\n" };
const CREATE = {
  sandbox: {
    name: "golden-sandbox",
    persistent: false,
    createdAt: 1700000000000,
    updatedAt: 1700000000000,
    currentSessionId: "sess_golden",
    status: "running",
  },
  session: {
    id: "sess_golden",
    memory: 4096,
    vcpus: 2,
    region: "iad1",
    timeout: 60000,
    status: "running",
    requestedAt: 1700000000000,
    createdAt: 1700000000000,
    cwd: "/vercel/sandbox",
    updatedAt: 1700000000000,
  },
  routes: [],
};

function serve(handler) {
  const server = http.createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => handler(req, res, req.url));
  });
  return new Promise((resolve) =>
    server.listen(0, "127.0.0.1", () => resolve({ server, port: server.address().port })),
  );
}

async function caseRun(name, fixture, fn) {
  const server = http.createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      const url = new URL(req.url, "http://127.0.0.1");
      const stub = pickResponse({ responses: fixture }, req.method, url.pathname);
      const status = stub.status ?? 200;
      const headers = { ...(stub.headers ?? {}) };
      let payload;
      if (stub.ndjson) {
        headers["content-type"] = headers["content-type"] ?? "application/x-ndjson";
        payload = Buffer.from(stub.ndjson.map((l) => JSON.stringify(l)).join("\n") + "\n");
      } else if (stub.rawUtf8 !== undefined) {
        payload = Buffer.from(stub.rawUtf8, "utf8");
      } else if (stub.body !== undefined) {
        headers["content-type"] = headers["content-type"] ?? "application/json";
        payload = Buffer.from(JSON.stringify(stub.body), "utf8");
      } else {
        payload = Buffer.alloc(0);
      }
      headers["content-length"] = String(payload.length);
      res.writeHead(status, headers);
      res.end(payload);
    });
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  const baseUrl = `http://127.0.0.1:${server.address().port}`;
  const opts = { baseUrl, token: "dummy-token-not-a-jwt", teamId: "team_dummy", projectId: "prj_dummy" };
  let outcome;
  const t0 = Date.now();
  try {
    outcome = { ok: true, value: await fn(opts) };
  } catch (e) {
    outcome = {
      ok: false,
      name: e?.name,
      message: e?.message,
      code: e?.code,
      cause: e?.cause?.message,
    };
  }
  out.write(JSON.stringify({ ts: new Date().toISOString(), case: name, ms: Date.now() - t0, ...outcome }) + "\n");
  console.log(`${outcome.ok ? "ACCEPTED" : "REJECTED"}  ${name}: ${outcome.ok ? JSON.stringify(outcome.value) : outcome.message.replace(/\s+/g, " ").slice(0, 240)}`);
  await new Promise((r) => server.close(r));
}

const CREATE_RESP = {
  "POST /v3/sandboxes": {
    status: 200,
    headers: { "content-type": "application/json" },
    body: CREATE,
  },
};
const cmdFixture = (stub) => ({
  ...CREATE_RESP,
  "POST /v2/sandboxes/sessions/*/cmd": stub,
});
const md = (lines) => ({ status: 200, headers: { "content-type": "application/x-ndjson" }, ndjson: lines });
const jb = (body) => ({ status: 200, headers: { "content-type": "application/json" }, body });
const sandbox = (opts) => Sandbox.create(opts);
const runWaiting = (opts) => sandbox(opts).then((s) => s.runCommand({ cmd: "echo", args: ["hello"] }));

// The accepted order, control.
await caseRun("ndjson-control-correct-order", cmdFixture(md([ROLE(null), LOG, ROLE(0)])), runWaiting);

// Wrong order #1: final line first.
await caseRun("ndjson-wrong-order-finished-first", cmdFixture(md([ROLE(0), LOG, ROLE(null)])), runWaiting);

// Wrong order #2: log line first.
await caseRun("ndjson-wrong-order-log-first", cmdFixture(md([LOG, ROLE(null), ROLE(0)])), runWaiting);

// Wrong content type on the waiting form.
await caseRun("waiting-wrong-content-type-json", cmdFixture(jb({ command: ROLE(0) })), runWaiting);

// Stream ends after metadata, never delivers the final line.
await caseRun("ndjson-missing-final-line", cmdFixture(md([ROLE(null), LOG])), runWaiting);

// exitCode non-numeric in final line.
await caseRun(
  "ndjson-final-exitcode-string",
  cmdFixture(md([ROLE(null), LOG, { command: { ...ROLE("0").command, exitCode: "0" } }])),
  runWaiting,
);

// Missing the metadata line entirely (logs straight away).
await caseRun("ndjson-missing-metadata-line", cmdFixture(md([LOG, ROLE(0)])), runWaiting);

// Does the SDK fall back to GET .../cmd/<id>/logs when the POST stream ends early?
await caseRun(
  "stream-ends-early-logs-recovery-endpoint",
  {
    ...CREATE_RESP,
    "POST /v2/sandboxes/sessions/*/cmd": md([ROLE(null)]),
    "GET /v2/sandboxes/sessions/*/cmd/*/logs": md([LOG, { stream: "stderr", data: "oops\n" }]),
    "GET /v2/sandboxes/sessions/*/cmd/*": md([ROLE(0)]),
  },
  runWaiting,
);

// Same, but the recovery GET carries no finished marker.
await caseRun(
  "logs-endpoint-without-finished-line",
  {
    ...CREATE_RESP,
    "POST /v2/sandboxes/sessions/*/cmd": md([ROLE(null)]),
    "GET /v2/sandboxes/sessions/*/cmd/*/logs": md([LOG]),
    "GET /v2/sandboxes/sessions/*/cmd/*": md([ROLE(0)]),
  },
  runWaiting,
);

// Recovery returns logs only, finished marker never arrives.
await caseRun(
  "logs-recovery-logs-only",
  {
    ...CREATE_RESP,
    "POST /v2/sandboxes/sessions/*/cmd": md([ROLE(null)]),
    "GET /v2/sandboxes/sessions/*/cmd/*/logs": md([LOG, { stream: "stderr", data: "oops\n" }]),
    "GET /v2/sandboxes/sessions/*/cmd/*": md([ROLE(0)]),
  },
  runWaiting,
);

// Detached form answered with NDJSON instead of JSON.
await caseRun(
  "detached-answered-with-ndjson",
  cmdFixture(md([ROLE(null), ROLE(null)])),
  (opts) => sandbox(opts).then((s) => s.runCommand({ cmd: "sleep", args: ["1"], detached: true })),
);

// baseUrl absent: where does it go? (Proves the seam is what redirects.)
await caseRun(
  "no-baseurl-uses-env-default",
  CREATE_RESP,
  async (opts) => {
    const saved = process.env.VERCEL_SANDBOX_API_URL;
    delete process.env.VERCEL_SANDBOX_API_URL;
    try {
      await Sandbox.create({ token: opts.token, teamId: opts.teamId, projectId: opts.projectId });
      return "created (unexpected)";
    } finally {
      if (saved !== undefined) process.env.VERCEL_SANDBOX_API_URL = saved;
    }
  },
);

// Env-var seam: no baseUrl param, VERCEL_SANDBOX_API_URL set.
await caseRun(
  "env-var-baseurl-seam",
  CREATE_RESP,
  async (opts) => {
    process.env.VERCEL_SANDBOX_API_URL = opts.baseUrl;
    try {
      const s = await Sandbox.create({ token: opts.token, teamId: opts.teamId, projectId: opts.projectId });
      return { name: s.name };
    } finally {
      delete process.env.VERCEL_SANDBOX_API_URL;
    }
  },
);

out.end();
