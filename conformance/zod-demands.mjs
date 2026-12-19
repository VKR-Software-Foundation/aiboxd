// Capture the iterative zod-demanded-field evidence.
// Runs the driver against increasingly minimal fixtures so the exact errors that
// forced each field are quoted verbatim into zod-demands.jsonl.
import { Sandbox } from "@vercel/sandbox";
import http from "node:http";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { createWriteStream } from "node:fs";
import { pickResponse } from "./recorder.mjs";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const out = createWriteStream(path.join(HERE, "zod-demands.jsonl"), { flags: "w" });

const SESSION = {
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
};
const SANDBOX = {
  name: "golden-sandbox",
  persistent: false,
  createdAt: 1700000000000,
  updatedAt: 1700000000000,
  currentSessionId: "sess_golden",
  status: "running",
};

async function probe(label, responseBody, call) {
  const fixture = {
    responses: {
      "POST /v3/sandboxes": {
        status: 200,
        headers: { "content-type": "application/json" },
        body: responseBody,
      },
      "GET /v2/sandboxes": {
        status: 200,
        headers: { "content-type": "application/json" },
        body: responseBody,
      },
    },
  };
  const server = http.createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      const url = new URL(req.url, "http://127.0.0.1");
      const stub = pickResponse(fixture, req.method, url.pathname);
      const payload = Buffer.from(JSON.stringify(stub.body ?? {}));
      res.writeHead(stub.status ?? 200, {
        "content-type": "application/json",
        "content-length": String(payload.length),
      });
      res.end(payload);
    });
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  const opts = {
    baseUrl: `http://127.0.0.1:${server.address().port}`,
    token: "dummy-token-not-a-jwt",
    teamId: "team_dummy",
    projectId: "prj_dummy",
  };
  let rec;
  try {
    await call(opts);
    rec = { probe: label, ok: true };
  } catch (e) {
    rec = { probe: label, ok: false, error: e?.message };
  }
  out.write(JSON.stringify(rec) + "\n");
  console.log(`${rec.ok ? "OK  " : "ERR "} ${label}${rec.ok ? "" : " :: " + rec.error.replace(/\s+/g, " ").slice(0, 400)}`);
  await new Promise((r) => server.close(r));
}

const create = (opts) => Sandbox.create(opts);
const list = (opts) => Sandbox.list(opts);

// Stage 0: empty object.
await probe("create/empty-body", {}, create);
// Stage 1: top-level objects present, but empty.
await probe("create/top-level-only", { sandbox: {}, session: {}, routes: [] }, create);
// Stage 2: sandbox filled, session still empty.
await probe("create/sandbox-filled", { sandbox: SANDBOX, session: {}, routes: [] }, create);
// Stage 3: session filled, sandbox empty.
await probe("create/session-filled", { sandbox: {}, session: SESSION, routes: [] }, create);
// Full: proves the field set is sufficient.
await probe("create/full", { sandbox: SANDBOX, session: SESSION, routes: [] }, create);

// List: empty, then partially filled.
await probe("list/empty-body", {}, list);
await probe("list/top-level-only", { sandboxes: [], pagination: {} }, list);
await probe("list/pagination-filled", { sandboxes: [], pagination: { count: 0, next: null } }, list);

out.end();
