// Driver: exercises the real @vercel/sandbox SDK against the local recorder.
// Every step is attempted independently; one failure never aborts the rest.
import { Sandbox } from "@vercel/sandbox";
import { createWriteStream } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { startRecorder } from "./recorder.mjs";

const HERE = path.dirname(fileURLToPath(import.meta.url));
const PORT = Number(process.env.RECORDER_PORT ?? 3999);
const CAPTURE = path.join(HERE, "capture.jsonl");
const STEPS = path.join(HERE, "steps.jsonl");

const rec = await startRecorder({ port: PORT, logFile: CAPTURE });
const baseUrl = rec.url;
const stepsOut = createWriteStream(STEPS, { flags: "w" });

function errText(e) {
  if (!e) return String(e);
  const parts = [`${e.name ?? "Error"}: ${e.message ?? String(e)}`];
  if (e.cause) parts.push(`cause: ${e.cause.message ?? String(e.cause)}`);
  if (e.issues) parts.push(`issues: ${JSON.stringify(e.issues)}`);
  return parts.join("\n");
}

async function step(name, fn) {
  const t0 = Date.now();
  try {
    const value = await fn();
    const rec = { ts: new Date().toISOString(), step: name, ok: true, ms: Date.now() - t0 };
    stepsOut.write(JSON.stringify(rec) + "\n");
    console.log(`OK   ${name} (${rec.ms}ms)`);
    return { ok: true, value };
  } catch (e) {
    const text = errText(e);
    const rec = { ts: new Date().toISOString(), step: name, ok: false, ms: Date.now() - t0, error: text };
    stepsOut.write(JSON.stringify(rec) + "\n");
    console.log(`FAIL ${name} (${rec.ms}ms)\n  ${text}`);
    return { ok: false, error: text };
  }
}

// Credentials: get-credentials.js:110-120 requires token+teamId+projectId
// alongside a custom baseUrl. A dummy token is not a JWT, so
// api-client.js:121-123 ensureValidToken returns before touching @vercel/oidc.
const opts = {
  baseUrl,
  token: "dummy-token-not-a-jwt",
  teamId: "team_dummy",
  projectId: "prj_dummy",
};
let sandbox = null;

await step("Sandbox.create", async () => {
  sandbox = await Sandbox.create({
    ...opts,
    image: "vercel/sandbox/universal:latest",
    timeout: 60_000,
    ports: [3000],
    env: { FOO: "bar" },
  });
  return { name: sandbox.name, id: sandbox.id };
});

await step("Sandbox.routes + domain", async () => {
  if (!sandbox) throw new Error("no sandbox (create failed)");
  const route = sandbox.routes.find((r) => r.port === 3000);
  if (!route) throw new Error(`routes ${JSON.stringify(sandbox.routes)} lack a port 3000 entry`);
  const base = new URL(baseUrl);
  const wantUrl = `${base.protocol}//${base.hostname}:3000`;
  if (route.url !== wantUrl) {
    throw new Error(`route.url ${JSON.stringify(route.url)}, want ${JSON.stringify(wantUrl)}`);
  }
  if (route.subdomain !== "golden-sandbox-3000") {
    throw new Error(`route.subdomain ${JSON.stringify(route.subdomain)}, want "golden-sandbox-3000"`);
  }
  const domain = sandbox.domain(3000);
  if (domain !== "https://golden-sandbox-3000.vercel.run") {
    throw new Error(`domain(3000) = ${JSON.stringify(domain)}, want "https://golden-sandbox-3000.vercel.run"`);
  }
  let threw = false;
  try {
    sandbox.domain(4000);
  } catch {
    threw = true;
  }
  if (!threw) throw new Error("domain(4000) did not throw for an undeclared port");
  return { domain, url: route.url, subdomain: route.subdomain };
});

await step("runCommand (waiting)", async () => {
  if (!sandbox) throw new Error("no sandbox (create failed)");
  const r = await sandbox.runCommand({ cmd: "echo", args: ["hello"] });
  return { exitCode: r.exitCode, keys: Object.keys(r) };
});

await step("runCommand (detached)", async () => {
  if (!sandbox) throw new Error("no sandbox (create failed)");
  const r = await sandbox.runCommand({ cmd: "sleep", args: ["1"], detached: true });
  return { keys: Object.keys(r), cwd: r.cwd };
});

await step("writeFiles", async () => {
  if (!sandbox) throw new Error("no sandbox (create failed)");
  await sandbox.writeFiles([{ path: "/tmp/hello.txt", content: Buffer.from("hello world\n") }]);
  return {};
});

await step("readFile", async () => {
  if (!sandbox) throw new Error("no sandbox (create failed)");
  const s = await sandbox.readFile({ path: "/tmp/hello.txt" });
  if (!s) return { found: false };
  const chunks = [];
  for await (const c of s) chunks.push(Buffer.from(c));
  return { found: true, bytes: Buffer.concat(chunks).length };
});

await step("mkDir", async () => {
  if (!sandbox) throw new Error("no sandbox (create failed)");
  await sandbox.mkDir("/tmp/newdir");
  return {};
});

await step("stdin (writeStdin + closeStdin)", async () => {
  if (!sandbox) throw new Error("no sandbox (create failed)");
  const cmd = await sandbox.runCommand({ cmd: "cat", detached: true, stdin: true });
  await cmd.writeStdin("ping-from-conformance\n");
  await cmd.closeStdin();
  return { keys: Object.keys(cmd) };
});

await step("stop", async () => {
  if (!sandbox) throw new Error("no sandbox (create failed)");
  const r = await sandbox.stop();
  return { keys: Object.keys(r ?? {}) };
});

await step("Sandbox.get", async () => {
  const s = await Sandbox.get({ ...opts, name: "golden-sandbox" });
  return { name: s.name, id: s.id };
});

await step("Sandbox.list", async () => {
  const pg = await Sandbox.list({ ...opts });
  const pages = [];
  for await (const page of pg.pages()) pages.push(page.length ?? page);
  return { pageCount: pages.length, sizes: pages };
});

await rec.close();
stepsOut.end();
console.log("\ndone; capture at " + CAPTURE);
