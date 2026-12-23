// Sample harness: a real `ai` tool loop whose model comes from an
// OPENAI-COMPATIBLE endpoint, driving three tools against a live aiboxd
// daemon:
//
//   createOpenAICompatible(baseURL, apiKey, model)
//        -> generateText -> tools
//        -> fetch_api    : curl inside the guest      (runCommand)
//        -> write_file   : sandbox.writeFiles([...])  (fs/write)
//        -> read_file    : sandbox.readFile(...)      (fs/read)
//
// This is a DEMONSTRATION HARNESS, not a feature. It proves the SDK surface an
// operator's agent will use, in the order that agent will use it: fetch an
// external API from inside the sandbox, persist the bytes into the guest, read
// them back.
//
// SDK SURFACE — read from the installed package, not remembered. The package
// this file resolves is demo/agent-loop/node_modules/@vercel/sandbox (5.4.1,
// declared in ../../package.json). Line numbers are from that install:
//   - runCommand: sandbox.d.ts:879
//       `runCommand(params: RunCommandParams): Promise<CommandFinished>`
//     RunCommandParams.cmd/args at session.d.ts:22-30; CommandFinished.stdout()
//     at command.d.ts:222; .exitCode at command.d.ts:301.
//   - writeFiles: sandbox.d.ts:977 and session.d.ts:354
//       `writeFiles(files: SandboxFileWrite[], opts?: {signal?}): Promise<void>`
//     SandboxFileWrite = `{ path: string; mode?: number } & FileContents`
//     (api-client/api-client.d.ts:13-16), and FileContents =
//     `{ content: string | Uint8Array } | { content?: undefined; localPath: string }`
//     (api-client/file-writer.d.ts:4-9). This harness passes {path, content}.
//   - readFile (the sandbox-level one asked for): sandbox.d.ts declares the
//     `fs: FileSystem` property, whose overloads are filesystem.d.ts:52-59:
//       `readFile(path, options?): Promise<Buffer>`
//       `readFile(path, options: {encoding: BufferEncoding} | BufferEncoding): Promise<string>`
//     There are TWO readFile shapes in this SDK and they are different calls:
//       - `sandbox.readFile({path})` -> session.d.ts:304-309, a STREAM or null.
//       - `sandbox.fs.readFile(path, "utf8")` -> filesystem.d.ts:56-59, a string.
//     This file uses `sandbox.fs.readFile`, the string form, because the
//     comparison below needs the bytes back as a string. `sandbox.readFile`
//     would hand back a NodeJS.ReadableStream that must be drained first.
//   - openai-compatible factory: @ai-sdk/openai-compatible/dist/index.d.ts:429
//       `createOpenAICompatible({ name, baseURL, apiKey? })`, settings at
//       index.d.ts:358-373 (baseURL required, apiKey `Resolvable<string>`).
//   - ai: `tool`, `jsonSchema`, `stepCountIs`, `generateText` — same shape the
//     existing agent-loop demo uses (ai@7.1.12; `inputSchema`, not
//     `parameters`; `stopWhen: stepCountIs(n)`, not `maxSteps`).
//
// WHY THIS FILE LIVES IN demo/agent-loop/ AND NOT demo/:
//   demo/ has no package.json, so a bare `import "@vercel/sandbox"` from
//   demo/*.mjs fails with ERR_MODULE_NOT_FOUND (that is why demo/stdin-probe.mjs
//   uses createRequire against demo/agent-loop/package.json). demo/agent-loop/
//   HAS both a package.json and node_modules, so a plain import resolves and
//   the harness needs no createRequire indirection. Verified before writing:
//   node_modules/ai, node_modules/@vercel/sandbox and
//   node_modules/@ai-sdk/openai-compatible all exist under demo/agent-loop/.
//
// ENVIRONMENT (nothing is defaulted — a default endpoint would silently point
// the harness somewhere the operator did not choose):
//   AIBOXD_URL          required. The daemon's base URL.
//   AIBOXD_AUTH_TOKEN   required. The token the daemon was started with.
//   OPENAI_BASE_URL       required unless --no-model. OpenAI-compatible base URL.
//   OPENAI_API_KEY        required unless --no-model. Key for that endpoint.
//   OPENAI_MODEL          required unless --no-model. The model id.
//   PROBE_URL             optional. Defaults to https://httpbin.org/json.
//
// MODES:
//   (default)  model in the loop; asserts the agent AND the sandbox surface.
//   --no-model tools called directly, NO `ai` call at all. Proves the sandbox
//              surface with zero model dependency. Its lines are prefixed
//              TOOLS-ONLY so they can never be mistaken for agent assertions.
//
// EXIT CODES: 0 all assertions passed; 1 a real assertion failed; 2 usage /
// missing env; 3 a secret appeared in this program's output.
//
// NOTHING HERE HAS BEEN RUN AGAINST A LIVE DAEMON OR A LIVE MODEL by its
// author. `node --check` is the only gate that has passed on it.

import { Sandbox } from "@vercel/sandbox";
import { createOpenAICompatible } from "@ai-sdk/openai-compatible";
import { generateText, jsonSchema, stepCountIs, tool } from "ai";

// ------------------------------------------------------------- output plumbing

// Every printed byte is recorded and redacted, and the guards go in before
// anything can throw, so no failure path can emit a key or token verbatim. This
// mirrors demo/agent-loop/main.mjs for the same reason.
const printed = [];

let KEY = "";
let AIBOXD_TOKEN = "";

function redact(s) {
  let text = String(s);
  if (KEY.length >= 8) text = text.split(KEY).join("***");
  if (AIBOXD_TOKEN.length >= 8) text = text.split(AIBOXD_TOKEN).join("***");
  return text;
}

function record(chunk) {
  printed.push(String(chunk));
  return redact(String(chunk));
}

function out(line = "") {
  process.stdout.write(record(line) + "\n");
}

function errLine(line = "") {
  process.stderr.write(record(line) + "\n");
}

function guarded(stream) {
  const write = stream.write.bind(stream);
  stream.write = (chunk, ...rest) => write(redact(String(chunk)), ...rest);
}
guarded(process.stdout);
guarded(process.stderr);

// ---------------------------------------------------------------- arguments

const argv = process.argv.slice(2);
const NO_MODEL = argv.includes("--no-model");
// --keep leaves the sandbox running after the assertions, so an operator can
// read host-side counters (iptables, ip netns) while the VM and its netns are
// still alive. Without it there is no window in which those can be observed:
// stop() tears the netns and every rule down. It prints the sandbox name so
// the operator knows what to delete.
const KEEP = argv.includes("--keep");
const unknown = argv.filter((a) => a !== "--no-model" && a !== "--keep");
if (unknown.length > 0) {
  errLine(`usage: unknown argument(s) ${JSON.stringify(unknown)}`);
  usageAndExit();
}

function usage() {
  errLine(
    "usage: AIBOXD_URL=http://127.0.0.1:<port> AIBOXD_AUTH_TOKEN=<token> " +
      "OPENAI_BASE_URL=<url> OPENAI_API_KEY=<key> OPENAI_MODEL=<model> " +
      "[PROBE_URL=<url>] node demo/agent-loop/multi-api.mjs [--no-model]",
  );
  errLine(
    "       --no-model runs the three tools directly with no `ai` call " +
      "(OPENAI_* are not required).",
  );
}

function usageAndExit() {
  usage();
  process.exit(2);
}

// --------------------------------------------------------------- env checks
//
// Sequential and named: the operator gets ONE precise missing variable per run
// rather than a compound message, and the message names the variable, not a
// vague "configuration error".

function requireEnv(name, why) {
  const value = process.env[name];
  if (value === undefined || value.trim() === "") {
    errLine(`FAILED: ${name} is not set. ${why}`);
    usageAndExit();
  }
  return value;
}

// NOT trimmed: aiboxd compares its configured token verbatim
// (aiboxd/internal/adapters/inbound/cli/options/auth/auth.go ResolveAuthToken), so trimming what is sent would
// turn a padded-but-correct token into a 401 on every request.
AIBOXD_TOKEN = requireEnv(
  "AIBOXD_AUTH_TOKEN",
  "aiboxd requires a bearer token on every route and refuses to start without one, " +
    "so this must be the SAME value the daemon was started with (-auth-token or " +
    "AIBOXD_AUTH_TOKEN). The value is never printed.",
);

const AIBOXD_URL = requireEnv(
  "AIBOXD_URL",
  "set this to the base URL of the running aiboxd, e.g. http://127.0.0.1:8081.",
).trim();

// The model endpoint. In --no-model mode none of these are read at all: the
// sandbox surface must be measurable without a model being in the loop.
let OPENAI_BASE_URL = "";
let OPENAI_MODEL = "";
if (!NO_MODEL) {
  OPENAI_BASE_URL = requireEnv(
    "OPENAI_BASE_URL",
    "this harness has NO default endpoint: point it at an OPENAI-COMPATIBLE API " +
      "base URL (e.g. a local llama.cpp/Ollama server that serves /v1, or any " +
      "compatible gateway). Use --no-model to exercise the sandbox tools with no model.",
  ).trim();
  KEY = requireEnv(
    "OPENAI_API_KEY",
    "an OPENAI-compatible endpoint needs a key on the Authorization header; supply the " +
      "value the endpoint expects (a placeholder is fine for a local server that ignores it).",
  );
  OPENAI_MODEL = requireEnv(
    "OPENAI_MODEL",
    "this harness does not guess a model id; set it to the id the endpoint serves. " +
      "The model MUST support tool calling — all three tools are function calls.",
  ).trim();
}

const PROBE_URL = process.env.PROBE_URL?.trim() || "https://httpbin.org/json";
const TARGET_DIR = "/tmp/probe";
const TARGET_PATH = `${TARGET_DIR}/result.json`;

// The response cap. The guest may produce any size of body; what crosses back
// into this program (and, in agent mode, into the model's context) is the first
// RESPONSE_CAP bytes, with a marker when it was cut. The cap is stated in the
// tool description too, so the model is not surprised by a truncated body.
const RESPONSE_CAP = 4096;
// The content written into the guest is the fetched body; bounded the same way
// so a pathological endpoint cannot push megabytes through writeFiles.
const WRITE_CAP = 64 * 1024;
const COMMAND_TIMEOUT_MS = 30_000;

// Sandbox client options, identical in shape to demo/agent-loop/main.mjs. The
// daemon expects these dummy ids: a custom baseUrl requires explicit
// token+teamId+projectId (utils/get-credentials.js:41-52).
const sandboxOpts = {
  baseUrl: AIBOXD_URL,
  token: AIBOXD_TOKEN,
  teamId: "team_dummy",
  projectId: "prj_dummy",
};

// --------------------------------------------------------------- assertions

// Each landed assertion records {ok, label, detail}. The summary reads ONLY
// this list, so a pass can never be printed that was not actually recorded.
const agentChecks = [];
const toolsOnlyChecks = [];

function check(list, ok, label, detail = "") {
  const entry = { ok: Boolean(ok), label, detail };
  list.push(entry);
  const verdict = entry.ok ? "PASS" : "FAIL";
  const suffix = detail ? ` — ${detail}` : "";
  out(`${verdict} ${label}${suffix}`);
  return entry.ok;
}

function summarize(list) {
  const failed = list.filter((c) => !c.ok);
  out(
    `${list.length - failed.length}/${list.length} passed` +
      (failed.length ? `; failing: ${failed.map((c) => c.label).join("; ")}` : ""),
  );
  return failed.length === 0;
}

function truncate(s, cap, what) {
  const text = String(s);
  if (text.length <= cap) return { text, truncated: false };
  return { text: text.slice(0, cap), truncated: true, cutAt: cap, what };
}

// Whatever a tool actually did, kept outside the model's account of it.
const evidence = {
  fetch: null, // {url, bytes, exitCode, body}
  write: null, // {path, bytes, content}
  read: null, // {path, content, matches}
  modelText: "",
};

// ---------------------------------------------------------------- the tools

// Each tool has ONE implementation used by both modes. In agent mode the tool
// objects wrap them; in --no-model mode the same functions are called directly,
// so the two modes cannot drift apart.

async function fetchApi(sandbox, url) {
  // curl argv, not a shell string: RunCommandParams runs cmd/args directly
  // (session.d.ts:22-30), so there is no shell to inject into.
  const result = await sandbox.runCommand({
    cmd: "wget",
    args: ["-q", "-O", "-", "-T", "20", url],
    timeoutMs: COMMAND_TIMEOUT_MS,
  });
  const stdout = await result.stdout();
  const stderr = await result.stderr();
  const body = String(stdout);
  const bounded = truncate(body, RESPONSE_CAP, "bytes");
  const record_ = {
    url,
    bytes: Buffer.byteLength(body, "utf8"),
    exitCode: result.exitCode,
    body,
    stderr: String(stderr),
  };
  evidence.fetch = record_;
  return {
    record: record_,
    forModel: {
      url,
      exitCode: result.exitCode,
      bytes: record_.bytes,
      body: bounded.text,
      truncated: bounded.truncated,
      note: bounded.truncated
        ? `body truncated to the first ${RESPONSE_CAP} bytes for this result`
        : "full body",
      stderr: String(stderr).slice(0, 512),
    },
  };
}

async function writeFile(sandbox, path, content) {
  // writeFiles (session.d.ts:354) takes SandboxFileWrite[] —
  // { path } & { content: string | Uint8Array } (api-client.d.ts:13-16 +
  // file-writer.d.ts:4-9), sent with extractDir "/" (session.js:448-456) so an
  // ABSOLUTE guest path is taken as written. The parent directory is created
  // first with `mkdir -p` over runCommand: whether the write route creates
  // missing parents server-side is NOT established here (session.js only shows
  // the client forwarding to writeFiles), so the harness does not rely on it.
  const dir = String(path).replace(/\/[^/]*$/, "");
  if (dir && dir !== path) {
    await sandbox.runCommand({ cmd: "mkdir", args: ["-p", dir], timeoutMs: COMMAND_TIMEOUT_MS });
  }
  await sandbox.writeFiles([{ path, content }]);
  const bytes = Buffer.byteLength(content, "utf8");
  evidence.write = { path, bytes, content };
  return { path, bytes };
}

async function readFile(sandbox, path) {
  // filesystem.d.ts:56-59 — the string overload.
  const content = await sandbox.fs.readFile(path, "utf8");
  evidence.read = { path, content: String(content) };
  return { path, content: String(content) };
}

// --------------------------------------------------- agent-mode tool objects

function buildTools(getSandbox) {
  const sandbox = () => {
    const s = getSandbox();
    if (!s) throw new Error("no sandbox: create() did not resolve");
    return s;
  };

  const fetch_api = tool({
    description:
      `Fetch a URL from INSIDE the sandbox VM by running wget, and return its body. ` +
      `Returns at most the first ${RESPONSE_CAP} bytes of the response; when it was ` +
      `longer, truncated=true and you are told so. Use an absolute http(s) URL.`,
    inputSchema: jsonSchema({
      type: "object",
      properties: {
        url: { type: "string", description: "Absolute URL to fetch, e.g. https://httpbin.org/json" },
      },
      required: ["url"],
      additionalProperties: false,
    }),
    execute: async ({ url }) => (await fetchApi(sandbox(), url)).forModel,
  });

  const write_file = tool({
    description:
      "Write a file INSIDE the sandbox VM. Takes an absolute path and the file's full " +
      "text content; parent directories are created. Returns the path and byte count.",
    inputSchema: jsonSchema({
      type: "object",
      properties: {
        path: { type: "string", description: `Absolute path in the sandbox, e.g. ${TARGET_PATH}` },
        content: { type: "string", description: "Complete file contents" },
      },
      required: ["path", "content"],
      additionalProperties: false,
    }),
    execute: async ({ path, content }) => writeFile(sandbox(), path, content),
  });

  const read_file = tool({
    description:
      "Read a file back from INSIDE the sandbox VM. Takes an absolute path and returns " +
      "its text. Use it to verify what write_file actually put in the guest.",
    inputSchema: jsonSchema({
      type: "object",
      properties: {
        path: { type: "string", description: `Absolute path in the sandbox, e.g. ${TARGET_PATH}` },
      },
      required: ["path"],
      additionalProperties: false,
    }),
    execute: async ({ path }) => readFile(sandbox(), path),
  });

  return { fetch_api, write_file, read_file };
}

// ------------------------------------------------------------------- prompt

function prompt() {
  return (
    `You have three tools that act inside a sandbox VM. Do this, in order, using them:\n` +
    `1. Use fetch_api to GET ${PROBE_URL}.\n` +
    `2. Use write_file to save exactly the response body it returned to ${TARGET_PATH}.\n` +
    `3. Use read_file to read ${TARGET_PATH} back.\n` +
    `Then tell me how many characters the file you read back contains, and whether ` +
    `it matches what you wrote. Call the tools; do not describe them instead of using them.`
  );
}

// ------------------------------------------------------------- transcript

function printCall(prefix, name, input, result) {
  const rendered = truncate(JSON.stringify(result), 300, "chars");
  out(`${prefix}${name}(${JSON.stringify(input)})`);
  out(`${prefix}  -> ${rendered.text}${rendered.truncated ? " …(cut)" : ""}`);
}

// ---------------------------------------------------------------- main body

let sandbox = null;
const created = { sandbox: null };

async function runNoModel() {
  out("MODE tools-only (no `ai` call; OPENAI_* not read)");
  out(`aiboxd : ${AIBOXD_URL}`);
  out(`probe    : ${PROBE_URL}`);
  out(`target   : ${TARGET_PATH}`);
  out("");

  created.sandbox = await Sandbox.create({
    ...sandboxOpts,
    image: "alpine:3.20",
    timeout: 120_000,
  });
  sandbox = created.sandbox;
  out(`created sandbox: ${sandbox.name}`);
  out("");

  // 1. fetch
  const fetched = await fetchApi(sandbox, PROBE_URL);
  printCall("TOOLS-ONLY ", "fetch_api", { url: PROBE_URL }, fetched.forModel);
  check(
    toolsOnlyChecks,
    fetched.record.exitCode === 0 && fetched.record.body.length > 0,
    "TOOLS-ONLY wget fetched a non-empty body from inside the guest",
    `exit=${fetched.record.exitCode} bytes=${fetched.record.bytes}` +
      (fetched.record.exitCode === 0 ? "" : ` stderr=${fetched.record.stderr.trim().slice(0, 200)}`),
  );

  // 2. write
  const content = truncate(fetched.record.body, WRITE_CAP, "bytes");
  const written = await writeFile(sandbox, TARGET_PATH, content.text);
  printCall("TOOLS-ONLY ", "write_file", { path: TARGET_PATH, content: `<${written.bytes} bytes>` }, written);
  check(toolsOnlyChecks, true, "TOOLS-ONLY writeFiles resolved", `path=${written.path} bytes=${written.bytes}`);

  // 3. read back
  const readBack = await readFile(sandbox, TARGET_PATH);
  printCall(
    "TOOLS-ONLY ",
    "read_file",
    { path: TARGET_PATH },
    { path: readBack.path, content: `<${readBack.content.length} chars>` },
  );
  check(
    toolsOnlyChecks,
    readBack.content === content.text,
    "TOOLS-ONLY read back inside the sandbox, content matches what was written",
    `wrote ${content.text.length} chars, read ${readBack.content.length} chars`,
  );

  out("");
  const ok = summarize(toolsOnlyChecks);
  out(`TOOLS-ONLY SUMMARY: ${ok ? "all sandbox-surface assertions passed" : "sandbox-surface assertions FAILED"}`);
  return ok;
}

async function runAgent() {
  out("MODE agent (model from an OpenAI-compatible endpoint)");
  out(`aiboxd : ${AIBOXD_URL}`);
  out(`model    : ${OPENAI_MODEL}`);
  out(`endpoint : ${OPENAI_BASE_URL}`);
  out(`probe    : ${PROBE_URL}`);
  out(`target   : ${TARGET_PATH}`);
  out("");

  const provider = createOpenAICompatible({
    name: "openai-compatible",
    baseURL: OPENAI_BASE_URL,
    // A function, so the key is resolved per request and never sits in module
    // state as a plain field the SDK might echo in an error.
    apiKey: () => KEY,
  });

  created.sandbox = await Sandbox.create({
    ...sandboxOpts,
    image: "alpine:3.20",
    timeout: 120_000,
  });
  sandbox = created.sandbox;
  out(`created sandbox: ${sandbox.name}`);
  out("");

  const tools = buildTools(() => created.sandbox);

  const { text, steps, toolCalls, finishReason } = await generateText({
    model: provider(OPENAI_MODEL),
    tools,
    // fetch -> write -> read -> final text is four steps; the budget allows a
    // retry of any single one.
    stopWhen: stepCountIs(8),
    prompt: prompt(),
  });

  out(`steps    : ${steps.length} (finishReason: ${finishReason})`);
  out(`tools    : ${Object.keys(tools).join(", ")}`);
  out("");

  out("tool calls the model chose:");
  if (toolCalls.length === 0) out("  (none)");
  for (const call of toolCalls) {
    out(`  ${call.toolName}(${truncate(JSON.stringify(call.input), 200, "chars").text})`);
  }
  out("");

  out("what each sandbox tool actually did (not the model's account):");
  out(`  fetch_api : ${evidence.fetch ? `exit=${evidence.fetch.exitCode} bytes=${evidence.fetch.bytes}` : "(never called)"}`);
  out(`  write_file: ${evidence.write ? `${evidence.write.path} (${evidence.write.bytes} bytes)` : "(never called)"}`);
  out(`  read_file : ${evidence.read ? `${evidence.read.path} (${evidence.read.content.length} chars)` : "(never called)"}`);
  out("");

  out("model's final text:");
  for (const line of String(text ?? "").split("\n")) out(`  ${line}`);
  out("");

  evidence.modelText = String(text ?? "");

  // ------------------------------------------------------------ assertions
  //
  // On the RECORDED evidence, never on the model's prose: a tool that throws
  // inside execute() is recorded by ai as an error tool result and generateText
  // still returns normally, so the model can "agree" with a failure.

  check(
    agentChecks,
    evidence.fetch !== null && evidence.fetch.exitCode === 0 && evidence.fetch.body.length > 0,
    "api fetched",
    evidence.fetch
      ? `${evidence.fetch.bytes} bytes (exit ${evidence.fetch.exitCode})`
      : "fetch_api never ran",
  );

  check(agentChecks, evidence.write !== null, "file written", evidence.write ? evidence.write.path : "write_file never ran");

  // The read-back comparison is done here, from this side, against the bytes
  // the write was HANDED — so a model that says "it matches" while the guest
  // holds something else fails.
  let matches = false;
  let compareDetail = "read_file never ran";
  if (evidence.write && evidence.read) {
    matches = evidence.read.content === evidence.write.content;
    compareDetail = `${evidence.write.path}: wrote ${evidence.write.content.length} chars, read ${evidence.read.content.length} chars`;
  }
  check(agentChecks, matches, "file read back inside the sandbox, content matches", compareDetail);

  check(
    agentChecks,
    evidence.modelText.trim() !== "",
    "model produced a final answer",
    `${evidence.modelText.trim().length} chars`,
  );

  out("");
  return summarize(agentChecks);
}

async function main() {
  if (NO_MODEL) {
    const ok = await runNoModel();
    return ok;
  }
  const ok = await runAgent();
  return ok;
}

let allPassed = false;
let failure = null;
try {
  allPassed = await main();
} catch (e) {
  failure = redact(`${e?.name ?? "Error"}: ${e?.message ?? e}`);
  if (e?.cause) failure += `\n  cause: ${redact(e.cause.message ?? String(e.cause))}`;
} finally {
  // Always stop, on every path including failure. A stop error must not mask
  // the original failure. --keep is the one exception, and it is explicit:
  // the sandbox is left for an operator to inspect and to delete by hand.
  if (sandbox && KEEP) {
    out(`KEEPING sandbox ${sandbox.name ?? "<unnamed>"} — delete it when done`);
  } else if (sandbox) {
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
} else if (!allPassed) {
  out(
    NO_MODEL
      ? "FAILED: one or more TOOLS-ONLY sandbox-surface assertions failed"
      : "FAILED: one or more agent assertions failed",
  );
  process.exitCode = 1;
} else {
  out(NO_MODEL ? "OK: sandbox surface passed (tools-only)" : "OK: agent and sandbox surface passed");
  process.exitCode = 0;
}

// The leak gate, after everything has been printed: `printed` holds every chunk
// written to either stream, so an error path that echoed a secret is caught too.
const transcript = printed.join("\n");
if (KEY.length >= 8 && transcript.includes(KEY)) {
  process.stderr.write("FATAL: the API key appeared in this program's output\n");
  process.exit(3);
}
if (AIBOXD_TOKEN.length >= 8 && transcript.includes(AIBOXD_TOKEN)) {
  process.stderr.write("FATAL: the aiboxd auth token appeared in this program's output\n");
  process.exit(3);
}
