// Guest-proof conformance: the assertions here are about what the GUEST said.
//
// This is deliberately NOT part of live.mjs (make conformance). That suite must
// keep proving 8/8 against the scripted fake backend, and both of its
// behavioural assertions are exactly the fake's scripted output —
// aiboxd/internal/composition/wiring/wiring.go NewScriptedStreamer scripts "hello\n"/exit 0
// then exit 7, and internal/adapters/outbound/fake/stream.go Start never reads the
// command. A fake therefore passes it. Adding a guest-specific step there would
// either break the fake gate or force the fake to imitate a guest, which is the
// thing being ruled out.
//
// So this is a separate suite, run by an operator against -backend=real only.
// It does not start or build a server: AIBOXD_URL must point at a real
// listener, and a missing value is a usage error, not a default. It exits
// non-zero on any failed assertion and stops every sandbox it created on every
// exit path.
//
// Every command goes through Sandbox.runCommand — the SDK's normal path — so
// each assertion is about what the guest returned, not about a side channel.
// The observed values are printed, not just pass/fail: the operator reads the
// guest's own words.
import { Sandbox } from "@vercel/sandbox";

const baseUrl = process.env.AIBOXD_URL?.trim();
if (!baseUrl) {
  console.error(
    "usage: AIBOXD_URL=http://127.0.0.1:<port> AIBOXD_AUTH_TOKEN=<token> node conformance/guest.mjs  (against aiboxd -backend=real)",
  );
  process.exit(2);
}

// The credential the daemon checks. aiboxd requires `Authorization: Bearer
// <token>` on every route and refuses to start without one, so this must be the
// same value the server was started with — the SAME variable `make conformance`
// uses (conformance/live.mjs), and the one `make conformance-guest` forwards.
//
// Unset is a usage error, like a missing AIBOXD_URL: the alternative is
// sending something the daemon will refuse, and reading the resulting 401 as a
// broken guest-proof suite. NOT trimmed — the daemon compares verbatim
// (aiboxd/internal/adapters/inbound/cli/options/auth/auth.go ResolveAuthToken), so trimming here would make a
// padded token pass this check and then 401 every request.
const token = process.env.AIBOXD_AUTH_TOKEN;
if (!token || token.trim() === "") {
  console.error(
    "usage: AIBOXD_URL=http://127.0.0.1:<port> AIBOXD_AUTH_TOKEN=<token> node conformance/guest.mjs  (against aiboxd -backend=real)",
  );
  process.exit(2);
}

const COMMAND_TIMEOUT_MS = Number(process.env.AIBOXD_COMMAND_TIMEOUT_MS ?? 60_000);

// The kernel release, MEASURED against a real guest — not inferred from the tree.
//
// aiboxd/internal/adapters/inbound/cli/options/assets/assetroot.go
// demoKernelRel defaults -kernel to
// kata/root/opt/kata/share/kata-containers/vmlinux.container under the asset
// root (resolved by ResolveDefaultAssets), a symlink to vmlinux-6.18.62-211,
// and aiboxd/internal/adapters/outbound/runtime/firecracker/boot/config/config.go:62-65
// renders no kernel-release boot arg. A real microVM answered `uname -sr` with "Linux 6.18.62", i.e.
// UTS_RELEASE is exactly "6.18.62", with no suffix. The "-211" in the asset
// filename is Kata's packaging suffix; it is NOT part of the kernel's version
// string and must not be read as one. The same guest's `uname -a` read
// "Linux guest-proof-a-... 6.18.62 #1 SMP Tue Nov 17 12:01:13 UTC 2026 x86_64
// Linux" — nodename is the sandbox id, so it is printed but never asserted.
//
// The value is asserted exactly: a prefix match would accept a guest running a
// different kernel that merely shares 6.18.62's leading digits.
const KERNEL_RELEASE = "6.18.62";

// uname -s -r prints TWO fields: sysname, then release. Parsing them apart is
// the whole point — matching the raw line against a release-only pattern
// rejects a correct answer.
const SYSNAME = "Linux";

// A guest kernel is not the host kernel. Without this, an aiboxd that exec'd
// on the host — or in a container sharing the host kernel — would satisfy the
// release check with the operator's own 6.18.62.
const HOST_KERNEL_MARKERS = ["microsoft", "wsl"];

// Per-run, and carried only by the argv: nothing else in the request contains
// it, and it is never expanded by a shell. Only a process that was really
// exec'd can report it back. It is in BOTH cmd and args, so no path in the
// request holds a copy a double could read.
const TOKEN = `aiboxd-guest-proof-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`;

// Per-run value carried ONLY in the create-time env, so a process that really
// received the container environment is the only one that can report it back.
const ENV_TOKEN = `aiboxd-env-proof-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`;

// Absolute, because the session's cwd is /vercel/sandbox (domain/working_dir.go:21).
const BOOT_ID = "/proc/sys/kernel/random/boot_id";

// The writable-layer probe, on the CONTAINER ROOTFS — deliberately not /tmp.
//
// aiboxd hands the guest an ext4 built from the OCI image as the container's
// storage (internal/adapters/kata/payloads.go:65 containerDevice, mounted at :60
// containerRootfsMount onto /dev/vdb). That makes the container rootfs the
// writable layer aiboxd provides, so it is where a persistence probe belongs.
// /tmp would be a weaker statement: if it were a tmpfs inside the container's
// mount namespace, a file there would persist across execs without ever
// reaching the storage aiboxd built. (The spec mounts no /tmp tmpfs —
// payloads.go:540-547 mounts /proc, /sys, /dev, /dev/pts, /dev/shm, /dev/mqueue
// — but an image's own /tmp is invisible from the spec, so /tmp stays untrusted.)
//
// What is asserted is that the file persists across two execs, NOT which
// filesystem backs "/": that layout is Kata's, not aiboxd's.
const PERSIST_PATH = "/aiboxd-writable-probe";

// The token is a real credential now, passed through the SDK's own `token`
// option exactly as live.mjs does (get-credentials.js:110-120 needs
// token+teamId+projectId beside a custom baseUrl). It is not a JWT, so no OIDC
// exchange happens.
const opts = {
  baseUrl,
  token,
  teamId: "team_dummy",
  projectId: "prj_dummy",
};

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

// runAsserted issues one command through the SDK, records one step, and returns
// the result for a later cross-check. A command that does not run at all is a
// failure, not a skipped step: the guest fact it rests on is then unproven.
async function runAsserted(sandbox, name, cmd, args, verify) {
  const t0 = Date.now();
  let r;
  try {
    const fin = await sandbox.runCommand({ cmd, args, timeoutMs: COMMAND_TIMEOUT_MS });
    r = { exitCode: fin.exitCode, stdout: await fin.stdout(), stderr: await fin.stderr() };
  } catch (e) {
    return { ok: record(name, false, Date.now() - t0, null, errText(e)), result: null };
  }
  const problems = verify(r);
  const ok = record(name, problems.length === 0, Date.now() - t0, `exitCode=${r.exitCode} stdout=${JSON.stringify(r.stdout)}`, problems.join("\n"));
  return { ok, result: r };
}

const created = [];

async function mustCreate(label, extra = {}) {
  const name = `${label}-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`;
  const t0 = Date.now();
  try {
    const sandbox = await Sandbox.create({
      ...opts,
      name,
      image: "vercel/sandbox/universal:latest",
      timeout: 120_000,
      ...extra,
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
  const a = await mustCreate("guest-proof-a", { env: { AIBOXD_ENV_PROBE: ENV_TOKEN } });
  if (!a) {
    record("guest proof", false, 0, null, "sandbox A was not created, so no guest could be asked anything (is AIBOXD_URL pointing at aiboxd -backend=real?)");
  } else {
    // 1. The guest's kernel, from the kernel the daemon boots.
    await runAsserted(a, "uname -sr: the guest runs the booted kernel", "/bin/uname", ["-s", "-r"], (r) => {
      const problems = [];
      if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
      const fields = r.stdout.trim().split(/\s+/).filter(Boolean);
      if (fields.length !== 2) {
        problems.push(
          `stdout ${JSON.stringify(r.stdout)} parses to ${fields.length} field(s) ${JSON.stringify(fields)}, want exactly 2 (sysname, release); a double that answers "hello\\n" for every command parses to 1 (internal/adapters/outbound/fake/stream.go:154-172)`,
        );
        return problems;
      }
      const [sysname, release] = fields;
      if (sysname !== SYSNAME) {
        problems.push(`sysname ${JSON.stringify(sysname)}, want ${JSON.stringify(SYSNAME)}`);
      }
      if (release !== KERNEL_RELEASE) {
        problems.push(
          `release ${JSON.stringify(release)}, want exactly ${JSON.stringify(KERNEL_RELEASE)}; the kernel the daemon boots is vmlinux-6.18.62-211 (aiboxd/internal/adapters/inbound/cli/options/assets/assetroot.go demoKernelRel -> kata/root/opt/kata/share/kata-containers/vmlinux.container) — the -211 is Kata's packaging suffix, not UTS_RELEASE`,
        );
      }
      return problems;
    });

    // 2. It is a guest, not the operator's kernel reached from a container.
    await runAsserted(a, "uname -a: a guest kernel, not the host", "/bin/uname", ["-a"], (r) => {
      const problems = [];
      if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
      if (!r.stdout.trim()) problems.push("uname -a returned no output");
      const lower = r.stdout.toLowerCase();
      const hits = HOST_KERNEL_MARKERS.filter((m) => lower.includes(m));
      if (hits.length) {
        problems.push(
          `uname -a mentions ${hits.map((h) => JSON.stringify(h)).join(", ")}: that is a host kernel reached from a container, not a guest with its own kernel`,
        );
      }
      return problems;
    });

    // 3. The guest ran THIS argv: the token exists nowhere except the argv.
    await runAsserted(a, "echo <per-run token>: the guest ran this argv", "/bin/echo", [TOKEN], (r) => {
      const problems = [];
      if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
      if (r.stdout !== `${TOKEN}\n`) {
        problems.push(
          `stdout ${JSON.stringify(r.stdout)}, want ${JSON.stringify(`${TOKEN}\n`)}; a scripted double pops a fixed step without reading the command (internal/adapters/outbound/fake/stream.go:154-172)`,
        );
      }
      return problems;
    });

    // 3a-bis. The create-time env reached the container: a shell expands
    // $AIBOXD_ENV_PROBE to the per-run value that existed only in the create
    // body. The fake backend cannot answer this (its streamer ignores env), so
    // this assertion belongs to the real-guest suite.
    await runAsserted(a, "sh -c 'printf %s \"$AIBOXD_ENV_PROBE\"': create env reached the guest", "/bin/sh", ["-c", 'printf %s "$AIBOXD_ENV_PROBE"'], (r) => {
      const problems = [];
      if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
      if (r.stdout !== ENV_TOKEN) {
        problems.push(
          `stdout ${JSON.stringify(r.stdout)}, want ${JSON.stringify(ENV_TOKEN)} — the create-time env AIBOXD_ENV_PROBE did not reach the container`,
        );
      }
      return problems;
    });

    // 3b. A file written in one exec is readable in the NEXT exec, in one sandbox.
    //
    // This is the whole claim, and it is the SDK contract a user observes.
    // Measured against a real guest: two runCommand calls, write then read back a
    // per-run token, and the read-back returned it byte-for-byte. (An earlier
    // hand measurement saw "persisted-3\n" for both.)
    //
    // The probe lives at PERSIST_PATH on the container rootfs rather than /tmp,
    // so the file is not on a path an image might have mounted in memory — see
    // the PERSIST_PATH comment. What the guest's storage LAYOUT is behind that
    // rootfs — block device, overlay, or something else — is deliberately NOT
    // asserted anywhere in this suite: aiboxd hands Kata an ext4 built from the
    // image, and what Kata mounts it as is Kata's to decide. Gating on the
    // device or fstype would fail on a legitimate Kata change for a reason that
    // is not an aiboxd defect. (A `df -P /` attribution step was removed for
    // exactly that reason; it also printed nothing while exiting 0 in a real
    // guest, so it could not have named the filesystem even if it were in scope.)
    //
    // The token goes in the WRITE command's ARGV only, and the expected value is
    // computed here, so no fixed script can satisfy it.
    const persistedToken = `aiboxd-persist-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`;
    const wrote = await runAsserted(
      a,
      `sh -c 'echo <token> > ${PERSIST_PATH}': the guest wrote its token`,
      "/bin/sh",
      ["-c", `echo ${persistedToken} > ${PERSIST_PATH} && cat ${PERSIST_PATH}`],
      (r) => {
        const problems = [];
        if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
        if (r.stdout !== `${persistedToken}\n`) {
          problems.push(
            `stdout ${JSON.stringify(r.stdout)}, want ${JSON.stringify(`${persistedToken}\n`)} (the write did not read back within the same exec)`,
          );
        }
        return problems;
      },
    );

    // The read-back is a SECOND, separate exec: that is the claim, and the only
    // one. The fake answers "hello\n"/exit 0 to every command and never reads
    // one, so a fixed script cannot equal a token generated for this run.
    const key = wrote.result?.stdout.trim() ?? "";
    const readBack = await runAsserted(
      a,
      `cat ${PERSIST_PATH} (second exec): the write persisted across execs`,
      "/bin/cat",
      [PERSIST_PATH],
      (r) => {
        const problems = [];
        if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
        const got = r.stdout.trim();
        if (got !== key) {
          problems.push(
            `read back ${JSON.stringify(got)} (raw stdout ${JSON.stringify(r.stdout)}), want ${JSON.stringify(key)} — the token written to ${PERSIST_PATH} in the previous exec (${JSON.stringify(wrote.result?.stdout ?? null)}); a guest that returns a fixed string for every command cannot match this`,
          );
        }
        return problems;
      },
    );

    // Cheap cleanup, best effort: the probe is at a fixed path, so a re-run would
    // otherwise leave it behind. It does NOT assert (no runAsserted): deleting is
    // hygiene, not a guest fact, and a step that failed here would cost the suite
    // a red that says nothing about the guest. A failed read-back leaves it for
    // inspection.
    const removed = await a.runCommand({ cmd: "/bin/rm", args: ["-f", PERSIST_PATH], timeoutMs: COMMAND_TIMEOUT_MS });
    const removedOut = await removed.stdout();
    const removedErr = await removed.stderr();
    if (removed.exitCode !== 0 && readBack.ok) {
      record(`rm -f ${PERSIST_PATH}: cleanup of the writable probe`, false, 0, `exitCode=${removed.exitCode} stdout=${JSON.stringify(removedOut)}`, removedErr || `exitCode ${JSON.stringify(removed.exitCode)}, want 0`);
    }

    // 4a. A per-boot fact from sandbox A.
    const idA = await runAsserted(a, `cat ${BOOT_ID} (sandbox A)`, "/bin/cat", [BOOT_ID], (r) => {
      const problems = [];
      if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
      if (!r.stdout.trim()) problems.push("boot_id is empty");
      return problems;
    });

    // 4b. The same fact from a second sandbox, which must disagree.
    const b = await mustCreate("guest-proof-b");
    const idB = b
      ? await runAsserted(b, `cat ${BOOT_ID} (sandbox B)`, "/bin/cat", [BOOT_ID], (r) => {
          const problems = [];
          if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
          if (!r.stdout.trim()) problems.push("boot_id is empty");
          return problems;
        })
      : { ok: false, result: null };

    const vA = idA.result?.stdout.trim() ?? "";
    const vB = idB.result?.stdout.trim() ?? "";
    const problems = [];
    if (!b) problems.push("sandbox B was not created, so boot_id cannot be shown to differ");
    if (!idA.ok || !idB.ok) problems.push("boot_id was not read from both sandboxes");
    if (vA && !/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(vA)) {
      problems.push(`sandbox A boot_id ${JSON.stringify(vA)} is not a UUID`);
    }
    if (vA && vB && vA === vB) {
      problems.push(`both sandboxes report boot_id ${JSON.stringify(vA)}; a per-boot value cannot repeat across two boots`);
    }
    record("boot_id is non-empty and differs between two sandboxes", problems.length === 0, 0, `A=${JSON.stringify(vA)} B=${JSON.stringify(vB)}`, problems.join("\n"));
    // 5. STOP / RESUME ROUND-TRIP. This is the one guest fact the fake backend
    // cannot produce and a plain exec-pair cannot: the sandbox is STOPPED, its
    // writable rootfs is preserved, and the SAME handle is asked to run a command
    // — which the SDK answers by sending the stopped session's 410, calling
    // GET ?resume=true, and retrying once on a FRESH VM (withResume,
    // sandbox.js:649-660). What is then asserted is that the guest that came back
    // is a NEW boot (a different boot_id) sitting on the OLD filesystem (the
    // marker written before the stop is byte-identical, and the resolver a fresh
    // netns was given is still named in /etc/resolv.conf).
    //
    // The marker path is PERSIST_PATH — the same container-rootfs location step
    // 3b proves writable, so this is the writable layer a resume has to carry.
    // The expectation is computed here (a per-run token that exists only in the
    // write's argv), so no fixed script can satisfy it.
    //
    // A FRESH sandbox (C) is used rather than A: A's write/read is the guard that
    // A and B see distinct boot_ids, and resuming A would consume a boot and
    // change its id under that comparison.
    const roundTripToken = `aiboxd-resume-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`;
    const c = await mustCreate("guest-proof-c");
    if (!c) {
      record("stop/resume round-trip", false, 0, null, "sandbox C was not created, so the resume round-trip could not run");
    } else {
      // 5a. Write the marker on the container rootfs, and record the boot_id
      // this FIRST VM is running.
      const wroteC = await runAsserted(
        c,
        `sh -c 'echo <token> > ${PERSIST_PATH}': the marker before the stop`,
        "/bin/sh",
        ["-c", `echo ${roundTripToken} > ${PERSIST_PATH} && cat ${PERSIST_PATH}`],
        (r) => {
          const problems = [];
          if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
          if (r.stdout !== `${roundTripToken}\n`) {
            problems.push(`stdout ${JSON.stringify(r.stdout)}, want ${JSON.stringify(`${roundTripToken}\n`)}`);
          }
          return problems;
        },
      );
      const bootBefore = await runAsserted(c, `cat ${BOOT_ID} (before the stop)`, "/bin/cat", [BOOT_ID], (r) => {
        const problems = [];
        if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
        if (!/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(r.stdout.trim())) {
          problems.push(`boot_id ${JSON.stringify(r.stdout.trim())} is not a UUID`);
        }
        return problems;
      });
      const resolvBefore = await runAsserted(c, "cat /etc/resolv.conf (before the stop)", "/bin/cat", ["/etc/resolv.conf"], (r) => {
        const problems = [];
        if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
        if (!r.stdout.trim()) problems.push("resolv.conf is empty");
        return problems;
      });

      // 5b. STOP. The sandbox is now Stopped with its writable preserved; the
      // handle still holds the OLD (stopped) session id.
      const stopT0 = Date.now();
      try {
        await c.stop();
        record("Sandbox.stop (writable preserved)", true, Date.now() - stopT0, c.name);
      } catch (e) {
        record("Sandbox.stop (writable preserved)", false, Date.now() - stopT0, null, errText(e));
      }
      const stoppedStatus = (await Sandbox.get({ ...opts, name: c.name })).status;
      record(
        "Sandbox.get after stop reports stopped",
        stoppedStatus === "stopped",
        Date.now() - stopT0,
        `status=${stoppedStatus}`,
        stoppedStatus === "stopped" ? "" : `status ${JSON.stringify(stoppedStatus)}, want "stopped"`,
      );

      // 5c. The marker must be in place AFTER the stop and BEFORE the resume, or
      // a resumed copy proves nothing about persistence. A read on the STOPPED
      // session id answers 410, which the SDK resumes automatically, so this
      // read is also the first proof that withResume fires for a real guest.
      const markerAfterStop = await runAsserted(
        c,
        `cat ${PERSIST_PATH} after the stop (this call resumes)`,
        "/bin/cat",
        [PERSIST_PATH],
        (r) => {
          const problems = [];
          if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
          if (r.stdout !== `${roundTripToken}\n`) {
            problems.push(
              `read back ${JSON.stringify(r.stdout)}, want ${JSON.stringify(`${roundTripToken}\n`)} — the marker written before the stop did not survive it (is this a real backend with a preserved writable?)`,
            );
          }
          return problems;
        },
      );
      const bootAfter = await runAsserted(c, `cat ${BOOT_ID} (after the resume)`, "/bin/cat", [BOOT_ID], (r) => {
        const problems = [];
        if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
        if (!r.stdout.trim()) problems.push("boot_id is empty");
        return problems;
      });
      const resolvAfter = await runAsserted(c, "cat /etc/resolv.conf (after the resume)", "/bin/cat", ["/etc/resolv.conf"], (r) => {
        const problems = [];
        if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
        if (!r.stdout.trim()) problems.push("resolv.conf is empty");
        return problems;
      });

      // 5d. The three claims, cross-checked from the steps above. boot_id MUST
      // differ (a fresh VM), the marker MUST be identical (the preserved disk),
      // and the resolver MUST still be present (a fresh netns, re-provisioned).
      const beforeId = bootBefore.result?.stdout.trim() ?? "";
      const afterId = bootAfter.result?.stdout.trim() ?? "";
      const rtProblems = [];
      if (!markerAfterStop.ok) rtProblems.push("the marker was not read back after the stop");
      if (!bootBefore.ok || !bootAfter.ok) rtProblems.push("boot_id was not read from both boots");
      if (!resolvBefore.ok || !resolvAfter.ok) rtProblems.push("/etc/resolv.conf was not read from both boots");
      if (beforeId && afterId && beforeId === afterId) {
        rtProblems.push(`boot_id is unchanged (${JSON.stringify(beforeId)}): the resume did not boot a fresh VM`);
      }
      if (wroteC.ok === false) rtProblems.push("the marker was not written before the stop");
      record(
        "stop/resume: marker persists, boot_id changes, DNS survives",
        rtProblems.length === 0,
        0,
        `boot_id ${JSON.stringify(beforeId)} -> ${JSON.stringify(afterId)}; marker ${JSON.stringify(roundTripToken)}; resolv ${JSON.stringify(resolvAfter.result?.stdout.trim() ?? "")}`,
        rtProblems.join("\n"),
      );
    }
  }

  // 6. SNAPSHOT ROUND-TRIP. The explicit-snapshot counterpart to step 5: a
  // running guest is CAPTURED (sandbox.snapshot() stops it and keeps its
  // writable rootfs), a NEW sandbox is created FROM that snapshot (no image —
  // the snapshot's own disk is restored, create.go:createFrom), and the guest
  // that boots from the copy must show the marker byte-identical and a
  // DIFFERENT boot_id. Then the snapshot is deleted: the copy made from it must
  // keep running, and the captured sandbox must still resume from its OWN disk.
  //
  // A FRESH sandbox (D) is used, not A/B/C: the resume step consumed C's boots,
  // and a capture stops its sandbox, so D is the only one left in a state this
  // step can own end to end.
  const snapToken = `aiboxd-snapshot-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`;
  const d = await mustCreate("guest-proof-d");
  if (!d) {
    record("snapshot round-trip", false, 0, null, "sandbox D was not created, so the snapshot round-trip could not run");
  } else {
    // 6a. write the marker on D's container rootfs and record this boot's id.
    const wroteD = await runAsserted(
      d,
      `sh -c 'echo <token> > ${PERSIST_PATH}': the marker before the snapshot`,
      "/bin/sh",
      ["-c", `echo ${snapToken} > ${PERSIST_PATH} && cat ${PERSIST_PATH}`],
      (r) => {
        const problems = [];
        if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
        if (r.stdout !== `${snapToken}\n`) problems.push(`stdout ${JSON.stringify(r.stdout)}, want ${JSON.stringify(`${snapToken}\n`)}`);
        return problems;
      },
    );
    const dIdBefore = await runAsserted(d, `cat ${BOOT_ID} (before the snapshot)`, "/bin/cat", [BOOT_ID], (r) => {
      const problems = [];
      if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
      if (!/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(r.stdout.trim())) {
        problems.push(`boot_id ${JSON.stringify(r.stdout.trim())} is not a UUID`);
      }
      return problems;
    });

    // 6b. CAPTURE. Snapshot is withResume-wrapped (sandbox.js:1092-1095), and D is
    // running, so no resume is triggered; the snapshot's own parser is the oracle.
    let snap = null;
    const snapT0 = Date.now();
    try {
      snap = await d.snapshot();
      record("sandbox.snapshot (status created)", snap.status === "created", Date.now() - snapT0, `id=${snap.snapshotId} sourceSession=${snap.sourceSessionId} regions=${JSON.stringify(snap.regions)}`);
    } catch (e) {
      record("sandbox.snapshot (status created)", false, Date.now() - snapT0, null, errText(e));
    }

    const dAfterCapture = await Sandbox.get({ ...opts, name: d.name });
    record(
      "Sandbox.get after snapshot reports stopped (stopReason snapshot)",
      dAfterCapture.status === "stopped" && dAfterCapture.session?.stopReason === "snapshot",
      Date.now() - snapT0,
      `status=${dAfterCapture.status} stopReason=${JSON.stringify(dAfterCapture.session?.stopReason ?? null)} currentSnapshotId=${JSON.stringify(dAfterCapture.currentSnapshotId ?? null)}`,
      dAfterCapture.status === "stopped" && dAfterCapture.session?.stopReason === "snapshot"
        ? ""
        : `status ${JSON.stringify(dAfterCapture.status)} stopReason ${JSON.stringify(dAfterCapture.session?.stopReason ?? null)}, want "stopped"/"snapshot"`,
    );

    // 6c. CREATE FROM the snapshot. No image: the restored disk is the image.
    let from = null;
    if (!snap) {
      record("create-from-snapshot", false, 0, null, "there is no snapshot to create from");
    } else {
      const name = `guest-proof-e-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`;
      const fromT0 = Date.now();
      try {
        from = await Sandbox.create({ ...opts, name, source: { type: "snapshot", snapshotId: snap.snapshotId }, timeout: 120_000 });
        created.push(from);
        record(
          `Sandbox.create (from snapshot ${snap.snapshotId})`,
          from.currentSnapshotId === snap.snapshotId,
          0,
          `${from.name} currentSnapshotId=${JSON.stringify(from.currentSnapshotId)}`,
          from.currentSnapshotId === snap.snapshotId ? "" : `currentSnapshotId ${JSON.stringify(from.currentSnapshotId)}, want ${JSON.stringify(snap.snapshotId)}`,
        );
      } catch (e) {
        record(`Sandbox.create (from snapshot ${snap.snapshotId})`, false, Date.now() - fromT0, null, errText(e));
      }
    }

    let markerFromCopy = { ok: false, result: null };
    let dIdAfter = { ok: false, result: null };
    if (from) {
      // 6d. the marker must be byte-identical on the booted copy — the restored
      // writable rootfs — and this is a FRESH boot, so boot_id must differ.
      markerFromCopy = await runAsserted(
        from,
        `cat ${PERSIST_PATH} on the sandbox created from the snapshot`,
        "/bin/cat",
        [PERSIST_PATH],
        (r) => {
          const problems = [];
          if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
          if (r.stdout !== `${snapToken}\n`) {
            problems.push(
              `read back ${JSON.stringify(r.stdout)}, want ${JSON.stringify(`${snapToken}\n`)} — the marker written before the capture did not reach the restored disk (is this a real backend with a reflink-capable -cache-dir?)`,
            );
          }
          return problems;
        },
      );
      dIdAfter = await runAsserted(from, `cat ${BOOT_ID} on the sandbox created from the snapshot`, "/bin/cat", [BOOT_ID], (r) => {
        const problems = [];
        if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
        if (!r.stdout.trim()) problems.push("boot_id is empty");
        return problems;
      });
    }

    // 6e. DELETE the snapshot. The copy keeps running (its writable is a reflink
    // copy, and the delete clears its currentSnapshotId), and D resumes from its
    // own preserved disk.
    let deleteOk = false;
    if (snap) {
      const delT0 = Date.now();
      try {
        await snap.delete();
        deleteOk = snap.status === "deleted";
        record("snapshot.delete", deleteOk, Date.now() - delT0, `id=${snap.snapshotId} status=${snap.status}`, deleteOk ? "" : `status ${JSON.stringify(snap.status)}, want "deleted"`);
      } catch (e) {
        record("snapshot.delete", false, Date.now() - delT0, null, errText(e));
      }
    }
    let copyStillRuns = { ok: false, result: null };
    if (from && deleteOk) {
      copyStillRuns = await runAsserted(from, `echo <token> on the copy after the snapshot delete`, "/bin/echo", [snapToken], (r) => {
        const problems = [];
        if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
        if (r.stdout !== `${snapToken}\n`) problems.push(`stdout ${JSON.stringify(r.stdout)}, want ${JSON.stringify(`${snapToken}\n`)}`);
        return problems;
      });
    }
    const dResumed = await runAsserted(
      d,
      `cat ${PERSIST_PATH} on the captured sandbox after the snapshot delete (this resumes)`,
      "/bin/cat",
      [PERSIST_PATH],
      (r) => {
        const problems = [];
        if (r.exitCode !== 0) problems.push(`exitCode ${JSON.stringify(r.exitCode)}, want 0`);
        if (r.stdout !== `${snapToken}\n`) {
          problems.push(`read back ${JSON.stringify(r.stdout)}, want ${JSON.stringify(`${snapToken}\n`)} — the captured sandbox lost its own disk when the snapshot was deleted`);
        }
        return problems;
      },
    );

    // 6f. the cross-checked claim.
    const dBeforeId = dIdBefore.result?.stdout.trim() ?? "";
    const dAfterId = dIdAfter.result?.stdout.trim() ?? "";
    const snapProblems = [];
    if (!snap) snapProblems.push("the snapshot was not created");
    if (!from) snapProblems.push("the sandbox created from the snapshot was not created");
    if (!markerFromCopy.ok) snapProblems.push("the marker was not read back on the copy");
    if (!(dIdAfter.ok && markerFromCopy.ok)) snapProblems.push("boot_id was not read on the copy");
    if (dBeforeId && dAfterId && dBeforeId === dAfterId) snapProblems.push(`boot_id is unchanged (${JSON.stringify(dBeforeId)}): the copy did not boot a fresh VM`);
    if (!deleteOk) snapProblems.push("the snapshot was not deleted");
    if (!copyStillRuns.ok) snapProblems.push("the copy did not run after the snapshot delete");
    if (!dResumed.ok) snapProblems.push("the captured sandbox did not resume from its own disk after the delete");
    record(
      "snapshot round-trip: marker persists on the copy, boot_id changes, delete is scoped",
      snapProblems.length === 0,
      0,
      `boot_id ${JSON.stringify(dBeforeId)} -> ${JSON.stringify(dAfterId)}; marker ${JSON.stringify(snapToken)}; copy still runs=${copyStillRuns.ok}; captured-resumed=${dResumed.ok}`,
      snapProblems.join("\n"),
    );
  }

} finally {
  // Close every sandbox on every exit path. Nothing above calls process.exit,
  // so this runs even when an assertion failed or a command threw.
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
