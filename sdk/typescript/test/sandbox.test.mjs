// The SDK sandbox facility: sdk/contract/sandbox-cases.json through the
// sandbox client against a stub node (and once online).
import { test, before, after, beforeEach } from "node:test";
import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

import * as sb from "../dist/esm/index.js";
import { reset, startStub } from "./helpers.mjs";

const contractDir = process.env.SUPERBASED_CONTRACT_DIR || join(dirname(fileURLToPath(import.meta.url)), "..", "..", "contract");
const FILE = join(contractDir, "sandbox-cases.json");
const C = existsSync(FILE) ? JSON.parse(readFileSync(FILE, "utf8")) : null;
const skip = !C && "sdk/contract is not present";

let stub;
before(async () => {
  stub = await startStub();
});
after(async () => {
  await stub?.close();
});
beforeEach(async () => {
  await reset();
  stub.requests.length = 0;
  stub.queue.length = 0;
  stub.handler = null;
});

const limits = (l) => (l ? { wallMs: l.wall_ms, outputBytes: l.output_bytes } : undefined);
const files = (fs) => (fs ?? []).map((f) => (f.bytes_b64 !== undefined ? { path: f.path, content: new Uint8Array(Buffer.from(f.bytes_b64, "base64")) } : { path: f.path, content: f.content }));
const boxWire = (b) => ({ id: b.id, profile: b.profile, isolation: b.isolation, network: b.network, expires_at: b.expiresAt, run_id: b.runId, backend: b.backend });
const runWire = (r) => ({
  exit_code: r.exitCode, outcome: r.outcome, stdout: r.stdout, stderr: r.stderr, stdout_truncated: r.stdoutTruncated,
  stderr_truncated: r.stderrTruncated, granted: r.granted, used: r.used, exec_id: r.execId, detail: r.detail,
});
const createOpts = (a) => {
  const o = {};
  if (a.profile !== undefined) o.profile = a.profile;
  if (a.minIsolation !== undefined) o.minIsolation = a.minIsolation;
  if (a.network !== undefined) o.network = a.network;
  if (a.ttl !== undefined) o.ttl = a.ttl;
  if (a.runId !== undefined) o.runId = a.runId;
  return o;
};

/** Runs one contract case's call; answers the result in wire names, or {error}, and the stream's events. */
async function perform(client, call) {
  const a = call.args ?? {};
  const o = call.options ?? {};
  try {
    switch (call.op) {
      case "requestToken": {
        const r = await client.requestAppToken(a.name);
        return { result: { app_id: r.appId, token: r.token, status: r.status } };
      }
      case "status": {
        const r = await client.status();
        const out = {};
        for (const k of ["app_id", "status", "backend", "quota"]) out[k] = r[k];
        return { result: out };
      }
      case "create":
        return { result: boxWire((await client.create(createOpts(a))).info) };
      case "writeFiles":
        return { result: { written: await client.box(call.box).writeFiles(files(a.files)) } };
      case "readFile": {
        const r = await client.box(call.box).readFile(a.path, a.max);
        return { result: { content_b64: Buffer.from(r.bytes).toString("base64"), truncated: r.truncated } };
      }
      case "run": {
        const cmd = a.argv ?? { code: a.code, runtime: a.runtime };
        const ro = { limits: limits(o.limits) };
        if (!o.stream) return { result: runWire(await client.box(call.box).run(cmd, ro)) };
        const st = client.box(call.box).run(cmd, { ...ro, stream: true });
        const events = [];
        for await (const ev of st) events.push({ type: ev.type, data: ev.data });
        return { events, result: runWire(await st.result) };
      }
      case "stop":
        return { result: { deleted: await client.box(call.box).stop() } };
      case "runCode": {
        const opts = { ...createOpts(a), runtime: a.runtime, files: a.files ? files(a.files) : undefined, limits: limits(a.limits) };
        return { result: runWire(await client.runCode(a.code, opts)) };
      }
    }
  } catch (e) {
    if (e instanceof sb.SandboxError) return { error: { code: e.code, status: e.status, message: e.message } };
    throw e;
  }
  throw new Error(`unknown op ${call.op}`);
}

function answer(c) {
  if (c.response.ndjson) return { status: c.response.status, body: c.response.ndjson.map((l) => JSON.stringify(l)).join("\n") + "\n" };
  return { status: c.response.status, body: c.response.body };
}

test("sandbox contract cases (local)", { skip }, async () => {
  for (const c of C.cases) {
    stub.requests.length = 0;
    stub.queue.push(answer(c));
    const client = new sb.SandboxClient({ nodeUrl: stub.url, appToken: C.token });
    const got = await perform(client, c.call);
    const req = stub.requests[0];
    assert.equal(req.method, c.request.method, `${c.name}: method`);
    const u = new URL(req.path, "http://x");
    assert.equal(u.pathname, c.request.path, `${c.name}: path`);
    if (c.request.query) assert.deepEqual(Object.fromEntries(u.searchParams), c.request.query, `${c.name}: query`);
    if (c.request.body !== undefined) assert.deepEqual(req.body, c.request.body, `${c.name}: body`);
    else assert.ok(req.body === undefined || (Buffer.isBuffer(req.body) && req.body.length === 0), `${c.name}: no body`);
    if (c.request.no_auth) assert.equal(req.headers.authorization, undefined, `${c.name}: no auth`);
    else assert.equal(req.headers.authorization, `Bearer ${C.token}`, `${c.name}: auth`);
    for (const h of ["origin", "referer", "sec-fetch-site", "sec-fetch-dest", "sec-fetch-user"]) assert.equal(req.headers[h], undefined, `${c.name}: no ${h}`);
    if (c.expect.error) assert.deepEqual(got.error, c.expect.error, `${c.name}: error`);
    else assert.deepEqual(got.result, c.expect.result, `${c.name}: result`);
    if (c.expect.events) assert.deepEqual(got.events, c.expect.events, `${c.name}: events`);
  }
});

test("sandbox online create uses the org prefix and the SDK key", { skip }, async () => {
  const c = C.cases.find((x) => x.name === C.online.case);
  stub.queue.push(answer(c));
  const client = new sb.SandboxClient({ target: "online", orgUrl: stub.url, apiKey: C.online.api_key });
  const got = await perform(client, c.call);
  assert.deepEqual(got.result, c.expect.result);
  assert.equal(new URL(stub.requests[0].path, "http://x").pathname, C.online.path);
  assert.equal(stub.requests[0].headers.authorization, `Bearer ${C.online.api_key}`);
});

test("sandbox reads the token from SUPERBASED_APP_TOKEN and refuses without one", { skip }, async () => {
  process.env.SUPERBASED_NODE_URL = stub.url;
  await assert.rejects(new sb.SandboxClient().create(), (e) => e instanceof sb.SandboxError && e.code === "unauthorized");
  assert.equal(stub.requests.length, 0, "no call without a token");
  process.env[sb.APP_TOKEN_ENV] = C.token;
  stub.queue.push({ status: 201, body: { box: { id: "sbx-env", network: "none", backend: "sandhold" } } });
  const box = await sb.sandbox.with({}).create();
  assert.equal(box.id, "sbx-env");
  assert.equal(stub.requests[0].headers.authorization, `Bearer ${C.token}`);
});
