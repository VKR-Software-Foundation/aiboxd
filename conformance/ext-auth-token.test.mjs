// Behavioural guard for the two SDK clients after the bearer-token change.
//
// `make conformance` is the suite with a live daemon behind it, so it cannot be
// run from a unit test. What CAN be asserted here, without a daemon and without
// a model, is the failure shape:
//
//   - an unset AIBOXD_AUTH_TOKEN is a usage error naming the variable, exit 2,
//     raised before anything is created — not a 401 from inside the SDK;
//   - the credential never appears in what the program prints, even when the
//     SDK's error body echoes it.
//
// The demo needs a model key to reach any network path, and an unreachable
// model is not the thing under test: the token checks are asserted to happen
// BEFORE the key is needed, which is why the unset-token run below is expected
// to fail on the token and not on OPENAI_API_KEY.
//
// Run with: node --test 'conformance/**/*.test.mjs' (from the repository root),
// or `npm test` in conformance/. A bare `node --test conformance/` does not work:
// Node treats the directory path as a module to execute, not as a scan root.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";

const here = dirname(fileURLToPath(import.meta.url));
const repo = join(here, "..");
const guest = join(repo, "conformance", "guest.mjs");
const demo = join(repo, "demo", "agent-loop", "main.mjs");

// A value long enough that redaction is meaningful, and distinctive enough that
// its presence anywhere in the output is unambiguous.
const TOKEN = "unit-test-auth-token-must-not-be-printed-0123456789";
const UNREACHABLE = "http://127.0.0.1:1";

function run(script, cwd, env) {
  // A closed port fails instantly, so a run that gets PAST its usage checks
  // reaches a network error rather than hanging.
  const base = { ...process.env };
  delete base.AIBOXD_AUTH_TOKEN;
  delete base.OPENAI_API_KEY;
  delete base.OPENAI_MODEL;
  const r = spawnSync(process.execPath, [script], {
    cwd,
    env: { ...base, ...env },
    encoding: "utf8",
    timeout: 20_000,
  });
  return { status: r.status, out: `${r.stdout ?? ""}${r.stderr ?? ""}` };
}

test("guest.mjs refuses to run without AIBOXD_AUTH_TOKEN, naming it", () => {
  const { status, out } = run(guest, repo, { AIBOXD_URL: UNREACHABLE });
  assert.equal(status, 2, `want exit 2 (the usage-error status), got ${status}. Output:\n${out}`);
  assert.match(out, /AIBOXD_AUTH_TOKEN/, "the refusal must name the variable");
  // Not the SDK's 401, and not an attempt: nothing was created.
  assert.doesNotMatch(out, /unauthorized|401|Sandbox\.create/i, `the run attempted a create:\n${out}`);
});

test("guest.mjs never prints the token it was given", () => {
  const { out } = run(guest, repo, { AIBOXD_URL: UNREACHABLE, AIBOXD_AUTH_TOKEN: TOKEN });
  assert.ok(!out.includes(TOKEN), `the token appeared in the output:\n${out}`);
});

test("the demo refuses to run without AIBOXD_AUTH_TOKEN, naming it", () => {
  const { status, out } = run(demo, join(repo, "demo", "agent-loop"), { AIBOXD_URL: UNREACHABLE });
  assert.equal(status, 2, `want exit 2 (the usage-error status), got ${status}. Output:\n${out}`);
  assert.match(out, /AIBOXD_AUTH_TOKEN/, "the refusal must name the variable");
  // The check must come before the model key is even needed: an operator who has
  // not set OPENAI_API_KEY must still be told about the token. (The usage line
  // names OPENAI_API_KEY; what must not appear is a key LOAD FAILURE.)
  assert.doesNotMatch(
    out,
    /FAILED:.*(OPENAI_API_KEY|auth\.json)/,
    `the demo complained about the model key instead:\n${out}`,
  );
  assert.doesNotMatch(out, /unauthorized|401/i, `the run attempted a request:\n${out}`);
});

test("the demo never prints the token it was given", () => {
  // With no model key the demo stops before any HTTP call, which is exactly the
  // path a leaking message would travel if it echoed its environment.
  const { out } = run(demo, join(repo, "demo", "agent-loop"), {
    AIBOXD_URL: UNREACHABLE,
    AIBOXD_AUTH_TOKEN: TOKEN,
  });
  assert.ok(!out.includes(TOKEN), `the token appeared in the output:\n${out}`);
});
