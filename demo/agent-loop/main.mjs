// Demo: a real LLM tool loop that does multi-step work inside a
// aiboxd-backed sandbox.
//
//   OpenAI-compatible provider -> generateText -> tools
//        -> @vercel/sandbox Sandbox.runCommand / Sandbox.fs.writeFile
//        -> aiboxd -> a real microVM
//
// Every API used here was read from the installed .d.ts files, not remembered:
//   - runCommand params form: @vercel/sandbox/dist/sandbox.d.ts:879
//     (`runCommand(params: RunCommandParams): Promise<CommandFinished>`),
//     RunCommandParams.cmd/args at session.d.ts:26-30,
//     CommandFinished.exitCode at command.d.ts:301, .stdout() at command.d.ts:222.
//   - filesystem API: `readonly fs: FileSystem` at sandbox.d.ts:401, with the
//     `node:fs/promises`-compatible shape documented at sandbox.d.ts:393-399.
//     The two methods this demo uses, verbatim from filesystem.d.ts:
//       :52-59  readFile(path, options?): Promise<Buffer> | Promise<string>
//       :67-70  writeFile(path, data: WriteFileData, options?): Promise<void>
//     The write is NOT a raw path POST: filesystem.js:143-159 forwards to
//     sandbox.writeFiles([{path, content}]), which session.js:448-456 sends
//     with extractDir "/" and cwd = session cwd, so an ABSOLUTE guest path is
//     taken as written (utils/normalizePath.js:16-21).
//   - stop condition: ai@7.1.12 dist/index-DSXVgTgz.d.ts:3864
//     `declare function isStepCount(stepCount)` exported as `stepCountIs`;
//     passed via `stopWhen` (GenerateTextOptions, same file :6297-6304).
//     `maxSteps` does not exist in this version.
//   - tool definition: `inputSchema`, not `parameters`
//     (@ai-sdk/provider-utils dist/index.d.ts:2440).
//
// Secrets: the API key is read from OPENAI_API_KEY only, and the program fails
// loudly if it is absent. The sandbox token is read from AIBOXD_AUTH_TOKEN.
// Neither is written to a file and every byte this program prints goes through
// redact(); final assertions prove both are absent from the output.
//
// The target is an aiboxd serving REAL microVMs (-backend=real). The fake
// backend is a scripted queue, so a run against it looks like success while
// exercising nothing; detectFakeBackend() below refuses it. The fake backend
// also wires no guest file system, so every fs tool gets a typed 501 from its
// own handler, which is reported as the fake-backend symptom it is.

import { createOpenAICompatible } from "@ai-sdk/openai-compatible";
import { Sandbox } from "@vercel/sandbox";
import { generateText, jsonSchema, stepCountIs, tool } from "ai";

// ------------------------------------------------------------- output plumbing

// Everything printed is recorded, and every write is redacted. The guards go
// in BEFORE anything else can throw, so even a key-load failure cannot emit an
// unredacted line.
const printed = [];

// Both secrets are declared here, BEFORE the guards, because redact() closes
// over them: the sandbox token is as sensitive as the model key in this program
// (it is the credential for a root-owned control plane), and an SDK error that
// echoes the Authorization value must not print it verbatim.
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

// ---------------------------------------------------------------- the secret

function loadKey() {
  const fromEnv = process.env.OPENAI_API_KEY?.trim();
  if (fromEnv) return { key: fromEnv, source: "OPENAI_API_KEY" };

  throw new Error("OPENAI_API_KEY is not set");
}

// The sandbox's credential. aiboxd requires `Authorization: Bearer <token>` on
// every route and refuses to start without one, so this must be the value the
// DAEMON was started with — the same variable `make conformance` uses
// (conformance/live.mjs), `make conformance-guest` forwards, and the operator
// sets once for all three tools.
//
// Resolved here, at load time, and not where the client options are built: an
// unset value must stop the program BEFORE a sandbox is created or a model is
// called, so the operator reads "AIBOXD_AUTH_TOKEN is not set" instead of a
// 401 raised from inside the SDK at the first request.
//
// NOT trimmed, deliberately: the daemon compares the configured token verbatim
// (aiboxd/internal/adapters/inbound/cli/options/auth/auth.go ResolveAuthToken), so trimming what is sent would let
// a padded token pass this check and then 401 every request. What the operator
// set is what is sent.
const AIBOXD_TOKEN_ENV = "AIBOXD_AUTH_TOKEN";
AIBOXD_TOKEN = process.env[AIBOXD_TOKEN_ENV] ?? "";
if (AIBOXD_TOKEN.trim() === "") {
  errLine(
    `usage: ${AIBOXD_TOKEN_ENV}=<token> AIBOXD_URL=http://127.0.0.1:<port> [OPENAI_API_KEY=...] ` +
      "node demo/agent-loop/main.mjs [--scenario=lorem|uname]",
  );
  errLine(
    `FAILED: ${AIBOXD_TOKEN_ENV} is not set. aiboxd requires a bearer token on every ` +
      "request and refuses to start without one, so this must be the SAME value the daemon " +
      "was started with (-auth-token or AIBOXD_AUTH_TOKEN). The value is not printed.",
  );
  process.exit(2);
}

// The model key is loaded AFTER the token check above, deliberately: an
// operator who has set neither variable is told about the token first, which is
// the credential this program cannot run without at all. Same error text and
// exit status as before the move.
let KEY_SOURCE = "";
try {
  ({ key: KEY, source: KEY_SOURCE } = loadKey());
} catch (e) {
  errLine(`FAILED: ${e?.message ?? e}`);
  process.exit(2);
}

// ---------------------------------------------------- fake-backend detection
//
// aiboxd's fake backend never reads the command. It pops a two-step queue
// (aiboxd/internal/composition/wiring/wiring.go NewScriptedStreamer):
//
//   1. stdout "hello\n", exit 0
//   2. stdout "",       exit 7   (and a third Start repeats this step,
//                                 fake/stream.go:196-219)
//
// Matching the exact pair alone would refuse a real guest that legitimately
// prints `hello\n` and exits 0, so the match is gated on the command: the
// script is only evidence of the fake when that command could not plausibly
// have produced the scripted step by itself.
//
// Conservative by design — a false negative (a fake run slipping through) is
// reported as such, never silently; a false positive would break a real run.
const SCRIPT_STEP_1 = { stdout: "hello\n", exitCode: 0 };
const SCRIPT_STEP_2 = { stdout: "", exitCode: 7 };

// Runs that could themselves print "hello\n".
const CAN_SAY_HAPPY_HELLO = [
  /(^|\/)(echo|printf|yes)$/,
  /(^|\/)(true|:)$/,
  /(^|\/)(sh|bash|dash|zsh|ash|ksh)$/,
  /(^|\/)(python3?|perl|ruby|node)$/,
  /(^|\/)(cat|head|sed|awk|env|envsubst|base64)$/,
];

function canLegitimatelyPrintHello(cmd, args) {
  const base = String(cmd ?? "").trim();
  if (CAN_SAY_HAPPY_HELLO.some((re) => re.test(base))) return true;
  // The literal must appear in the argv or in a -c script for a shell or
  // interpreter: `uname -a` cannot produce it, `bash -c 'echo hello'` can.
  return args.some((a) => String(a).includes("hello"));
}

// Runs that could themselves exit 7.
const CAN_EXIT_7 = [
  /(^|\/)(sh|bash|dash|zsh|ash|ksh)$/,
  /(^|\/)(python3?|perl|ruby|node)$/,
  /(^|\/)(false|exit|test|\[)$/,
  /(^|\/)(curl|wget|grep|xargs|make|npm|git|go)$/, // documented/common exit-7 users
];

function canLegitimatelyExit7(cmd, args) {
  const base = String(cmd ?? "").trim();
  if (CAN_EXIT_7.some((re) => re.test(base))) return true;
  // An explicit 7 in the argv is the command asking for it.
  return args.some((a) => /(^|\s)7($|\s)/.test(String(a)));
}

// Returns a refusal message when `run` is the scripted fake's answer to a
// command that could not have produced it, else null.
function detectFakeBackend(run) {
  const isStep1 = run.stdout === SCRIPT_STEP_1.stdout && run.exitCode === SCRIPT_STEP_1.exitCode;
  const isStep2 = run.stdout === SCRIPT_STEP_2.stdout && run.exitCode === SCRIPT_STEP_2.exitCode;
  if (!isStep1 && !isStep2) return null;

  if (isStep1 && canLegitimatelyPrintHello(run.cmd, run.args)) return null;
  if (isStep2 && canLegitimatelyExit7(run.cmd, run.args)) return null;

  const which = isStep1
    ? `stdout exactly ${JSON.stringify(SCRIPT_STEP_1.stdout)} with exit ${SCRIPT_STEP_1.exitCode}`
    : `empty stdout with exit ${run.exitCode}`;
  return (
    `aiboxd answered with the fake backend's scripted step (${which}) for ` +
    `\`${run.cmd} ${JSON.stringify(run.args)}\`, a command that cannot produce it. ` +
    `NO REAL SANDBOX WAS EXERCISED. Start aiboxd with -backend=real ` +
    `(fake backend: aiboxd/internal/composition/wiring/wiring.go NewScriptedStreamer) and re-run.`
  );
}

// ------------------------------------------------------- diagnosing an fs 501
//
// fs/write, fs/read and fs/mkdir are all bound in the route table and have real
// handlers. Their 501 comes from the handler, not from the dispatcher: the
// handler's "no guest file system is wired" branch answers
// not_implemented when the daemon was started with -backend=fake. All three are
// wired only for -backend=real (SetFileSystem,
// aiboxd/internal/adapters/inbound/cli/daemonrun/serve.go:140-142;
// wiring.FileSystem in aiboxd/internal/composition/wiring/wiring.go:158-163
// returns nil for any other backend), so a 501 from any of them is
// evidence about the BACKEND, never about a missing route.
//
// The backend is decided by evidence this program already has — the scripted
// step match in detectFakeBackend — never by the status code alone. The SDK
// surfaces the 501 as an APIError carrying `response.status` and the decoded
// body (api-client/api-error.js:10-19).

// The daemon's own message body, when it carried one: the only direct statement
// of which handler branch answered.
function errorBodyMessage(e) {
  const fromBody = e?.json?.error?.message;
  if (typeof fromBody === "string" && fromBody !== "") return fromBody;
  return typeof e?.message === "string" ? e.message : "";
}

// `route` is the route this demo called ("fs/write" | "fs/read"), and
// `backend` is "fake" | "real" | "unknown" from backendEvidence() below — never
// from this status code.
function describeNotImplemented(e, { route, backend }) {
  const status = e?.response?.status;
  if (status !== 501) return null;
  const code = e?.json?.error?.code ?? "(no error.code)";
  const daemon = errorBodyMessage(e);
  const said = daemon ? ` The daemon said: ${daemon}` : "";
  // The body never ends a sentence of its own, and the next sentence starts
  // with the route name, so it needs its own stop.
  const stop = daemon.trim().endsWith(".") ? "" : ".";

  if (backend === "fake") {
    return (
      `HTTP 501 (${code}) from ${route}.${said}${stop} ` +
      `This is the fake backend: ${route} has a handler, but no guest file system is wired for it ` +
      `(aiboxd/internal/adapters/inbound/cli/daemonrun/serve.go:140-142, real backend only), so the handler's unset branch ` +
      `answers "no guest file system is wired". The demo requires -backend=real. ` +
      `A fake run can never exercise a file write or a file read.`
    );
  }

  if (backend !== "real") {
    // No run in this loop matched the fake's scripted step, so this program has
    // NO evidence either way. Calling that "real" is the very unverified
    // assertion this split exists to remove.
    return (
      `HTTP 501 (${code}) from ${route}.${said}${stop} ` +
      `${route} has a handler, but the guest file system is wired only for ` +
      `-backend=real, and this program has no evidence either way about the backend at this point ` +
      `(no command had produced the fake's scripted step yet, and an unattempted run is not ` +
      `evidence of a real one). The demo requires -backend=real; re-run against it.`
    );
  }

  // Real backend, fs route, and still 501: the composition root did NOT wire the
  // guest file system for a backend that has a guest. That is a daemon wiring
  // defect, not a backend mismatch, and it is named as such.
  return (
    `HTTP 501 (${code}) from ${route}.${said}${stop} ` +
    `${route} has a handler, and every command in this run answered without the fake backend's ` +
    `scripted step, but the daemon said "not implemented". SetFileSystem ` +
    `(aiboxd/internal/adapters/inbound/cli/daemonrun/serve.go:140-142) is what makes ${route} serve, so the ` +
    `daemon is not wiring the guest file system it should for a real backend. This is an aiboxd ` +
    `wiring defect, NOT a backend mismatch: the client cannot fix it, and the remedy is in the daemon.`
  );
}

// The backend is not inferred from any response body: it is the same evidence
// detectFakeBackend already gates on, read LIVE at the moment a 501 arrives.
// Reading it there (not once at load) is the point: a write attempted before any
// command has run carries no backend evidence, and answering "real" in that
// state is the unverified assertion this split exists to remove.
function backendEvidence() {
  for (const run of toolRuns) if (detectFakeBackend(run) !== null) return "fake";
  return toolRuns.length > 0 ? "real" : "unknown";
}

// ------------------------------------------------------------------ scenario
//
// The scenario is a flag with an env fallback, e.g.
//   --scenario=uname            or  AGENT_SCENARIO=uname
// Default is `lorem`: a multi-step task the MODEL is not told how to sequence.
const SCENARIOS = ["lorem", "uname"];

function parseScenario(argv, env) {
  const fromFlag = argv.find((a) => a.startsWith("--scenario="));
  if (fromFlag) return { value: fromFlag.slice("--scenario=".length), source: "--scenario" };
  if (env) return { value: env, source: "AGENT_SCENARIO" };
  return { value: "lorem", source: "default" };
}

const argv = process.argv.slice(2);

// ---------------------------------------------------------------- the input

const AIBOXD_URL = process.env.AIBOXD_URL?.trim();
if (!AIBOXD_URL) {
  errLine(
    "usage: AIBOXD_AUTH_TOKEN=<token> AIBOXD_URL=http://127.0.0.1:<port> [OPENAI_API_KEY=...] " +
      "node demo/agent-loop/main.mjs [--scenario=lorem|uname]",
  );
  errLine(`       scenarios: ${SCENARIOS.join(", ")} (default: lorem; env AGENT_SCENARIO)`);
  process.exit(2);
}

const { value: SCENARIO, source: SCENARIO_SOURCE } = parseScenario(
  argv,
  process.env.AGENT_SCENARIO?.trim(),
);
if (!SCENARIOS.includes(SCENARIO)) {
  errLine(
    `usage: unknown scenario ${JSON.stringify(SCENARIO)} (from ${SCENARIO_SOURCE}). ` +
      `Choices: ${SCENARIOS.join(", ")}.`,
  );
  errLine("usage: AIBOXD_AUTH_TOKEN=<token> AIBOXD_URL=http://127.0.0.1:<port> node demo/agent-loop/main.mjs [--scenario=lorem|uname]");
  process.exit(2);
}

const MODEL_ID = process.env.OPENAI_MODEL?.trim();
if (!MODEL_ID) {
  errLine("OPENAI_MODEL is not set: name the model your OPENAI_BASE_URL endpoint serves.");
  process.exit(2);
}
const BASE_URL = process.env.OPENAI_BASE_URL?.trim() || "https://api.openai.com/v1";
const COMMAND_TIMEOUT_MS = Number(process.env.AIBOXD_COMMAND_TIMEOUT_MS ?? 20_000);

// Credentials for the sandbox client. get-credentials requires token+teamId+
// projectId next to a custom baseUrl (get-credentials.js:110-120), and the token
// now has to be one the daemon accepts. It is still not a JWT, so no OIDC
// exchange happens (conformance/live.mjs:21-29).
const sandboxOpts = {
  baseUrl: AIBOXD_URL,
  token: AIBOXD_TOKEN,
  teamId: "team_dummy",
  projectId: "prj_dummy",
};

// The scenario's target path. Absolute on purpose: session cwd is
// /vercel/sandbox (aiboxd/internal/domain/working_dir.go:21), and the SDK's
// fs/write takes an absolute guest path as written (session.js:448-456).
const TARGET_DIR = "/vercel/sandbox/notes";
const TARGET_PATH = `${TARGET_DIR}/README.md`;

// Lorem ipsum, ~4 short paragraphs, so a model cannot reproduce it from the
// prompt — it has to be written into the guest.
const LOREM = [
  "Lorem ipsum dolor sit amet, consectetur adipiscing elit, sed do eiusmod tempor",
  "incididunt ut labore et dolore magna aliqua.",
  "",
  "Ut enim ad minim veniam, quis nostrud exercitation ullamco laboris nisi ut",
  "aliquip ex ea commodo consequat.",
  "",
  "Duis aute irure dolor in reprehenderit in voluptate velit esse cillum dolore",
  "eu fugiat nulla pariatur.",
  "",
  "Excepteur sint occaecat cupidatat non proident, sunt in culpa qui officia",
  "deserunt mollit anim id est laborum.",
].join("\n");

// ---------------------------------------------------------------- the demo

let sandbox = null;

// Proof the tools did more than exist: set only inside execute().
const toolRuns = []; // run_in_sandbox
const fileWrites = []; // write_file
const fileReads = []; // read_file
// write_file's content per path, for the post-loop comparison. The printed
// summary only needs path+bytes; the check must use the bytes the tool was
// HANDED, not the model's rendering of them.
const writeContents = new Map();
// fs-tool errors, recorded so the demo reports a 501/refusal itself.
const toolFailures = [];

const model = createOpenAICompatible({
  name: "openai-compatible",
  baseURL: BASE_URL,
  // A function, so the key is fetched lazily and never sits in module state
  // as a plain field the SDK might echo in an error.
  apiKey: () => KEY,
});

const runInSandbox = tool({
  description:
    "Run a command inside the sandbox VM. Returns the command's stdout and exit code. " +
    "Pass cmd (the program) and args (its arguments) separately; this does not go through a shell.",
  // FlexibleSchema is Schema | LazySchema | StandardSchema | ZodType
  // (provider-utils index.d.ts:899) — a bare object is none of them, so the
  // JSON Schema goes through jsonSchema() (:907).
  inputSchema: jsonSchema({
    type: "object",
    properties: {
      cmd: { type: "string", description: "The program to execute, e.g. uname" },
      args: { type: "array", items: { type: "string" }, description: "Arguments, e.g. [\"-a\"]" },
    },
    required: ["cmd", "args"],
    additionalProperties: false,
  }),
  execute: async ({ cmd, args }) => {
    const result = await sandbox.runCommand({
      cmd,
      args,
      timeoutMs: COMMAND_TIMEOUT_MS,
    });
    const stdout = await result.stdout();
    const exitCode = result.exitCode;
    const run = { cmd, args, stdout, exitCode };
    toolRuns.push(run);
    // Refuse the scripted fake immediately: its answer came back through the
    // real SDK, so nothing downstream can tell it from a real guest's.
    const refusal = detectFakeBackend(run);
    if (refusal) throw new Error(refusal);
    return { stdout, exitCode };
  },
});

const writeFile = tool({
  description:
    "Create or overwrite a file inside the sandbox VM. Takes an absolute path and the " +
    "file's full text content. Returns the absolute path and the number of bytes written.",
  inputSchema: jsonSchema({
    type: "object",
    properties: {
      path: { type: "string", description: "Absolute path in the sandbox, e.g. /vercel/sandbox/notes/README.md" },
      content: { type: "string", description: "Complete file contents" },
    },
    required: ["path", "content"],
    additionalProperties: false,
  }),
  execute: async ({ path, content }) => {
    // filesystem.d.ts:67-70 — writeFile(path, data, options?): Promise<void>.
    // data is WriteFileData = string | Buffer | Uint8Array (:4), so the string
    // goes through as utf8 (filesystem.js:153).
    let bytes = 0;
    try {
      await sandbox.fs.writeFile(path, content);
      bytes = Buffer.byteLength(content, "utf8");
    } catch (e) {
      const notImplemented = describeNotImplemented(e, { route: "fs/write", backend: backendEvidence() });
      // Recorded regardless: the refusal is reported by THIS program after the
      // loop, not left to the model to paraphrase. `message` is the bare
      // reason; the tool and path are separate fields so the summary prints
      // them once.
      const message = notImplemented ?? `${e?.name ?? "Error"}: ${e?.message ?? e}`;
      toolFailures.push({ tool: "write_file", path, message, notImplemented: notImplemented !== null });
      throw new Error(`write_file ${path}: ${message}`);
    }
    // Kept for the post-loop comparison: the verification must compare the
    // guest's bytes to what the tool was HANDED, not to the model's prose.
    writeContents.set(path, content);
    fileWrites.push({ path, bytes });
    return { path, bytes };
  },
});

// --------------------------------------------------------------- read_file
//
// fs/read is implemented and bound in the daemon
// (aiboxd/internal/adapters/inbound/daemon/router_routes.go bindFsRead ->
// aiboxd/internal/adapters/inbound/daemon/handlers/fs_read_mkdir.go
// handleFsRead), and wired for -backend=real via
// SetFileSystem (aiboxd/internal/adapters/inbound/cli/daemonrun/serve.go:140-142). It is offered here for
// the same reason fs/write is: it is served by the target daemon.
//
// A missing file is NOT an error from the daemon: fs/read answers 404 for it,
// the SDK turns that 404 into null
// (@vercel/sandbox/dist/api-client/api-client.js:419 in readFile, which
// filesystem.js:132 calls), and fs.readFile then THROWS an ENOENT for the null
// (filesystem.js:133: `if (buffer === null) throw fsError("ENOENT", ...)`).
// So the tool reports "not found" for that code itself instead of handing the
// model a stack trace, and keeps every other failure distinct.
const readFile = tool({
  description:
    "Read a file from inside the sandbox VM and return its text. Takes an absolute path. " +
    "Returns { path, content }, or { path, found: false } when there is no such file.",
  inputSchema: jsonSchema({
    type: "object",
    properties: {
      path: { type: "string", description: "Absolute path in the sandbox, e.g. /vercel/sandbox/notes/README.md" },
    },
    required: ["path"],
    additionalProperties: false,
  }),
  execute: async ({ path }) => {
    // filesystem.d.ts:56-59 — readFile(path, {encoding} | BufferEncoding): Promise<string>.
    let content;
    try {
      content = await sandbox.fs.readFile(path, "utf8");
    } catch (e) {
      // The SDK's designed "no such file" answer: a 404 became a null buffer,
      // and readFile reports that as an ENOENT (filesystem.js:133).
      if (e?.code === "ENOENT") {
        fileReads.push({ path, content: null, found: false });
        return { path, found: false, note: "no such file" };
      }
      const notImplemented = describeNotImplemented(e, { route: "fs/read", backend: backendEvidence() });
      const message = notImplemented ?? `${e?.name ?? "Error"}: ${e?.message ?? e}`;
      toolFailures.push({ tool: "read_file", path, message, notImplemented: notImplemented !== null });
      throw new Error(`read_file ${path}: ${message}`);
    }
    fileReads.push({ path, content, found: true });
    return { path, content };
  },
});

const SCENARIO_DEFS = {
  lorem: {
    label: "lorem: write a README.md inside the guest, then prove it is there",
    tools: { run_in_sandbox: runInSandbox, write_file: writeFile, read_file: readFile },
    // Deliberately states the OUTCOME and the paths, never the steps. The model
    // must decide that it needs mkdir, then write, then verify — and now that
    // read_file is offered, it may verify with a tool rather than a command.
    prompt:
      `In the sandbox, create the file ${TARGET_PATH}. Its content must be lorem ipsum text ` +
      `(several lines of it), and the file must end up with exactly that text, not an empty file. ` +
      `When you are done, verify from inside the sandbox that the file exists and that it contains ` +
      `the text you wrote, then report what you verified.`,
  },
  uname: {
    label: "uname: run one command and report it",
    tools: { run_in_sandbox: runInSandbox },
    prompt:
      "Use the run_in_sandbox tool to run `uname -a` in the sandbox, then report exactly " +
      "what it printed. You must call the tool; do not describe a sandbox instead of using it.",
  },
};

const scenario = SCENARIO_DEFS[SCENARIO];

async function main() {
  out(`aiboxd : ${AIBOXD_URL}`);
  out(`model     : ${MODEL_ID}`);
  out(`scenario  : ${SCENARIO} (${scenario.label}; from ${SCENARIO_SOURCE})`);
  out(`key       : from ${KEY_SOURCE} (redacted; any occurrence prints as ***)`);
  out(`aiboxd  : auth token from ${AIBOXD_TOKEN_ENV} (redacted; any occurrence prints as ***)`);
  out("");

  sandbox = await Sandbox.create({
    ...sandboxOpts,
    image: "vercel/sandbox/universal:latest",
    timeout: 60_000,
  });
  out(`created sandbox: ${sandbox.name}`);
  out("");

  const { text, steps, toolCalls, toolResults, finishReason } = await generateText({
    model: model(MODEL_ID),
    tools: scenario.tools,
    // A multi-step task needs room for: pick a tool, read the result, pick the
    // next one, read that, ... The model is not told the sequence, so the
    // budget must permit a real one (mkdir, write, read/ls, report) plus the
    // step that produces the final text.
    stopWhen: stepCountIs(8),
    prompt: scenario.prompt,
  });

  out(`steps     : ${steps.length} (finishReason: ${finishReason})`);
  // Stated from the object actually handed to generateText, not from memory: a
  // tool that is not in this list cannot be selected.
  out(`tools     : ${Object.keys(scenario.tools).join(", ")}`);
  out(`read_file : ${"read_file" in scenario.tools ? "OFFERED" : "absent from the toolset"}`);
  out("");

  // The tool calls the model chose, in order.
  out("tool calls the model chose:");
  if (toolCalls.length === 0) {
    out("  (none)");
  } else {
    for (const call of toolCalls) {
      out(`  ${call.toolName}(${JSON.stringify(call.input)})`);
    }
  }
  out("");

  // The commands it asked for.
  out("commands it asked for:");
  if (toolRuns.length === 0) {
    out("  (none reached the sandbox)");
  } else {
    for (const run of toolRuns) {
      out(`  ${run.cmd} ${JSON.stringify(run.args)}`);
    }
  }
  out("");

  // The real stdout and exit code, as the sandbox returned them.
  out("sandbox command results:");
  if (toolRuns.length === 0) {
    out("  (none)");
  } else {
    for (const run of toolRuns) {
      out(`  exitCode: ${run.exitCode}`);
      out("  stdout  :");
      for (const line of String(run.stdout).replace(/\n$/, "").split("\n")) out(`    ${line}`);
    }
  }
  out("");

  out("files the model wrote (write_file):");
  if (fileWrites.length === 0) {
    out("  (none)");
  } else {
    for (const w of fileWrites) out(`  ${w.path} (${w.bytes} bytes)`);
  }
  out("");

  out("files the model read back (read_file):");
  if (!("read_file" in scenario.tools)) {
    out("  (tool not offered by this scenario)");
  } else if (fileReads.length === 0) {
    out("  (none)");
  } else {
    for (const r of fileReads) {
      out(r.found ? `  ${r.path} (${String(r.content).length} chars)` : `  ${r.path} (not found)`);
    }
  }
  out("");

  // The demo's own record of an fs refusal, not the model's account of it.
  out("filesystem tool failures:");
  if (toolFailures.length === 0) {
    out("  (none)");
  } else {
    for (const f of toolFailures) out(`  ${f.tool} ${f.path}: ${f.message}`);
  }
  out("");

  out("model's final text:");
  for (const line of String(text ?? "").split("\n")) out(`  ${line}`);
  out("");

  // ------------------------------------------------------------ verification
  //
  // Everything below runs AFTER the model's loop and does not read its prose.
  // A throw inside a tool's execute() does not fail generateText: ai@7.1.12
  // records it as an error tool result and returns normally, so the model can
  // "agree" with a refusal and still finish. The checks are therefore on the
  // RECORDED executions and on a command issued from here.

  // 1. Fake backend, over every recorded command — including the ones the model
  //    ran as a fallback after an fs refusal, which is what extends the old
  //    check to the new scenario. Checked BEFORE the filesystem refusal: a real
  //    fake run is the more specific fact, and a 501 recorded before the scripted
  //    step was seen could otherwise be reported as a real-backend wiring defect.
  for (const run of toolRuns) {
    const refusal = detectFakeBackend(run);
    if (refusal) throw new Error(refusal);
  }

  // 2. A filesystem tool refused with 501 and nothing written. The message is
  //    the one describeNotImplemented produced for THIS route and the backend
  //    evidence available at the time, so an unimplemented route is never
  //    reported as a backend mismatch, and a wiring defect is never reported as
  //    a wrong backend.
  if (SCENARIO === "lorem" && fileWrites.length === 0) {
    const fsRefusal = toolFailures.find((f) => f.notImplemented);
    if (fsRefusal) throw new Error(`${fsRefusal.tool} ${fsRefusal.path}: ${fsRefusal.message}`);
  }

  // 3. Something must have run, or the model described a sandbox instead of
  //    using one.
  if (SCENARIO === "uname") {
    if (toolRuns.length === 0) {
      const results =
        toolResults.length === 0
          ? "no tool results were produced"
          : `${toolResults.length} tool result(s) but no execution`;
      throw new Error(
        `the model never ran a command: ${results}. ` +
          `toolCalls=${toolCalls.length}, steps=${steps.length}. ` +
          `A confident-sounding answer without a sandbox run is a failure, not a result.`,
      );
    }
    return;
  }

  // lorem scenario.
  if (toolRuns.length === 0 && fileWrites.length === 0) {
    throw new Error(
      `the model neither ran a command nor wrote a file: toolCalls=${toolCalls.length}, ` +
        `steps=${steps.length}. A confident-sounding answer without sandbox work is a failure.`,
    );
  }

  // 4. NO FILE WRITTEN -> FAIL, regardless of what the model said.
  if (fileWrites.length === 0) {
    throw new Error(
      `no file was written (toolCalls=${toolCalls.length}, steps=${steps.length}, ` +
        `filesystem tool failures=${toolFailures.length}); there is nothing to verify. ` +
        `The model's report is not evidence.`,
    );
  }

  // 5. The file it claimed to write must be the path this scenario asked for.
  if (!fileWrites.some((w) => w.path === TARGET_PATH)) {
    throw new Error(
      `write_file never wrote ${TARGET_PATH}; paths written: ` +
        `${fileWrites.map((w) => w.path).join(", ") || "(none)"}.`,
    );
  }

  // 6. A REAL command, issued from here, reading what the guest actually has.
  out(`verifying ${TARGET_PATH} from outside the model's loop:`);
  out(`  $ cat ${TARGET_PATH}`);
  const cat = await sandbox.runCommand({ cmd: "cat", args: [TARGET_PATH], timeoutMs: COMMAND_TIMEOUT_MS });
  const catOut = await cat.stdout();
  const catErr = await cat.stderr();
  const catRun = { cmd: "cat", args: [TARGET_PATH], stdout: catOut, exitCode: cat.exitCode };
  for (const line of String(catOut).replace(/\n$/, "").split("\n")) out(`    ${line}`);
  out(`  exitCode: ${cat.exitCode}`);
  out("");

  // The verification command is subject to the same fake check as the model's:
  // a fake backend cannot answer `cat <absolute path>`.
  const catRefusal = detectFakeBackend(catRun);
  if (catRefusal) throw new Error(catRefusal);

  if (cat.exitCode !== 0) {
    throw new Error(
      `${TARGET_PATH} is not readable in the guest: \`cat\` exited ${cat.exitCode}` +
        `${catErr ? `: ${String(catErr).trim()}` : ""}. The model reported success; the guest disagrees.`,
    );
  }

  // 7. The guest's bytes must match the content the write tool was handed, so a
  //    model that "claims" a file but wrote an empty one fails here. What this
  //    does NOT prove is provenance: it says the guest holds this content at
  //    this path, not that fs/write is what put it there. fs/write's own
  //    delivery IS proven, but separately: `make conformance-fs`
  //    (conformance/fs-write.mjs) writes through the route and checks the guest
  //    bytes back — 13/13 steps ok against -backend=real on 2026-12-18. This
  //    check is about guest state, so authorship is still not asserted here.
  const written = lastContentFor(fileWrites, TARGET_PATH);
  if (written === null) {
    throw new Error(
      `write_file recorded ${TARGET_PATH} but no content was kept for it ` +
        `(internal: a write without comparable content)`,
    );
  }
  const expected = normalizeForCompare(written);
  const actual = normalizeForCompare(catOut);
  if (actual !== expected) {
    throw new Error(
      `the guest's ${TARGET_PATH} does not match the content write_file was handed: ` +
        `expected ${expected.length} chars, read back ${actual.length}. ` +
        `The model's summary claims success; the read-back disagrees.`,
    );
  }

  out(`VERIFIED: ${TARGET_PATH} exists in the guest and its contents match the content ` +
    `write_file was handed (${Buffer.byteLength(written)} bytes written; ` +
    `${expected.length} chars compared after trimming trailing whitespace).`);
  // Provenance is deliberately not claimed above: fs/write's own delivery is
  // proven by `make conformance-fs` (conformance/fs-write.mjs, 13/13 on a real
  // guest, 2026-12-18), but that is a different run. This check proves what the
  // guest holds at that path here, not which call put it there.
  out(`NOTE: that is the guest's state at ${TARGET_PATH} after the loop, not proof that ` +
    `fs/write authored it. fs/write delivery is proven separately by \`make conformance-fs\`.`);
}

function lastContentFor(writes, path) {
  if (!writes.some((w) => w.path === path)) return null;
  const content = writeContents.get(path);
  return content === undefined ? null : content;
}

// A trailing newline difference is not a content failure: `cat` reproduces the
// bytes and the tool wrote exactly the string, but a model may append "\n" in
// one place and not the other. Whitespace at the ends is the only tolerance.
function normalizeForCompare(s) {
  return String(s).replace(/[ \t]+$/gm, "").trim();
}

let failure = null;
try {
  await main();
} catch (e) {
  // Errors can carry headers, a body, or a cause that mentions the key.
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

// The gate: build the final output string and prove neither secret is in it.
// `printed` holds every chunk written to either stream, so a leak through an
// error path is caught too.
const output = printed.join("\n");
if (KEY.length >= 8 && output.includes(KEY)) {
  // Not through out()/errLine(): those would re-record and could mask the state.
  process.stderr.write("FATAL: the API key appeared in this program's output\n");
  process.exit(3);
}
// Same gate for the sandbox credential. print-then-check order is unchanged: a
// leaked value is what makes this exit non-zero, so it cannot be suppressed.
if (AIBOXD_TOKEN.length >= 8 && output.includes(AIBOXD_TOKEN)) {
  process.stderr.write("FATAL: the aiboxd auth token appeared in this program's output\n");
  process.exit(3);
}
