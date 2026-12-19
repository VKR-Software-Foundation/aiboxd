// Contract recorder: plain Node http server, no framework.
// Logs every request + response to JSONL and replies from stubs/responses.json.
// Run standalone: node recorder.mjs [port]
// Imported by driver.mjs: startRecorder({ port, logFile }) -> { url, close, setFixture }
import http from "node:http";
import { createWriteStream, readFileSync, existsSync } from "node:fs";
import { fileURLToPath } from "node:url";
import path from "node:path";

const HERE = path.dirname(fileURLToPath(import.meta.url));

export function loadFixture(file) {
  return JSON.parse(readFileSync(file, "utf8"));
}

// Pick the response for a request. Fixtures are keyed "METHOD /path".
// A path may contain `*`. Most-specific (longest literal prefix, then longest
// pattern) wins; `METHOD *` is the per-method catch-all.
export function pickResponse(fixture, method, pathname, reqBodyJson = null) {
  const matches = [];
  for (const key of Object.keys(fixture.responses)) {
    const [m, p] = key.split(" ");
    if (m !== method && m !== "*") continue;
    const body = fixture.responses[key];
    if (p === "*") {
      if (m === method) matches.push({ body, score: -1 });
      continue;
    }
    const re = new RegExp(
      "^" + p.split("*").map((s) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")).join(".*") + "$",
    );
    if (re.test(pathname)) {
      const literalLen = p.replace(/\*/g, "").length;
      matches.push({ body, score: literalLen * 100 + (m === method ? 50 : 0) });
    }
  }
  matches.sort((a, b) => b.score - a.score);
  const picked = matches.length > 0 ? matches[0].body : fixture.responses[`* ${method}`];
  if (picked && Array.isArray(picked.byBody)) {
    const hit = picked.byBody.find((alt) =>
      Object.entries(alt.when ?? {}).every(([k, v]) => reqBodyJson && reqBodyJson[k] === v),
    );
    return hit ?? picked.byBody[picked.byBody.length - 1];
  }
  return picked ?? {
    status: 501,
    headers: { "content-type": "application/json" },
    body: { error: { message: `recorder: no fixture for ${method} ${pathname}` } },
  };
}

function bodyToString(body) {
  return body.length === 0 ? "" : body.toString("utf8");
}

export async function startRecorder({ port = 3999, logFile = null } = {}) {
  const fixtureFile = path.join(HERE, "stubs", "responses.json");
  let fixture = loadFixture(fixtureFile);
  const out = logFile
    ? createWriteStream(logFile, { flags: "a" })
    : createWriteStream(path.join(HERE, "capture.jsonl"), { flags: "a" });
  const server = http.createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", () => {
      const raw = Buffer.concat(chunks);
      const url = new URL(req.url, `http://127.0.0.1:${port}`);
      let reqJson = null;
      if (/json/.test(req.headers["content-type"] || "") && raw.length) {
        try {
          reqJson = JSON.parse(raw.toString("utf8"));
        } catch {
          reqJson = null;
        }
      }
      const stub = pickResponse(fixture, req.method, url.pathname, reqJson);

      const isBinary = /octet-stream|gzip|tar/.test(req.headers["content-type"] || "");
      const reqRec = {
        ts: new Date().toISOString(),
        dir: "request",
        method: req.method,
        path: url.pathname,
        query: url.search,
        headers: req.headers,
        body_bytes: raw.length,
        body_utf8: isBinary ? null : bodyToString(raw),
        body_b64: isBinary ? raw.toString("base64") : null,
      };
      out.write(JSON.stringify(reqRec) + "\n");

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

      const respRec = {
        ts: new Date().toISOString(),
        dir: "response",
        method: req.method,
        path: url.pathname,
        status,
        headers,
        body_bytes: payload.length,
        body_utf8: /json|text/.test(headers["content-type"] || "") ? payload.toString("utf8") : null,
        body_b64: /json|text/.test(headers["content-type"] || "") ? null : payload.toString("base64"),
      };
      out.write(JSON.stringify(respRec) + "\n");

      res.writeHead(status, headers);
      res.end(payload);
    });
  });

  await new Promise((resolve) => server.listen(port, "127.0.0.1", resolve));
  const url = `http://127.0.0.1:${port}`;

  return {
    url,
    port,
    setFixture(next) {
      fixture = next;
    },
    reloadFixture() {
      fixture = loadFixture(fixtureFile);
    },
    close() {
      return new Promise((resolve) => server.close(resolve)).then(
        () => new Promise((resolve) => out.end(resolve)),
      );
    },
  };
}

if (process.argv[1] && fileURLToPath(import.meta.url) === path.resolve(process.argv[1])) {
  const port = Number(process.argv[2] ?? 3999);
  if (!existsSync(path.join(HERE, "stubs", "responses.json"))) {
    console.error("missing stubs/responses.json");
    process.exit(1);
  }
  const rec = await startRecorder({ port });
  console.log(`recorder listening on ${rec.url}`);
}
