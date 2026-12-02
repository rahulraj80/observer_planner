/**
 * Sandboxes for your app (the SDK sandbox facility; the shared cases are
 * `sdk/contract/sandbox-cases.json`).
 *
 * Run code your app or its model wrote in a sandbox, not on your machine:
 *
 * ```ts
 * import { sandbox } from "@superbased/sdk";
 * const box = await sandbox.create({ profile: "py-data", network: "none", ttl: 600 });
 * await box.writeFiles([{ path: "main.py", content: "print(6 * 7)" }]);
 * const r = await box.run(["python3", "main.py"]);          // whole result
 * for await (const ev of box.run({ code: "print(1)" }, { stream: true })) console.log(ev);
 * const out = await box.readFile("out.txt");
 * await box.stop();
 * const one = await sandbox.runCode("print(42)");            // one-shot box
 * ```
 *
 * Backend-neutral: a box is an id, a profile a name kept on the backend,
 * isolation one of `process`, `container`, `userspace_kernel` or `hw_vm`,
 * and the network `none` (the default) or `internet`. The node runs it on
 * the SandHold node it is connected to; the SandHold key never reaches the
 * app.
 *
 * Auth: locally, a node-issued app token (`sbat1_...`, scope `sdk:sandbox`):
 * ask for one with {@link requestAppToken}, have a person approve it on the
 * Observer dashboard (Terminals > Sandboxes > Apps), then pass it as
 * `appToken` or set `SUPERBASED_APP_TOKEN`. Online (`target: "online"`), the
 * organization's `/v1/sdk/sandbox` with an SDK key holding `sdk:sandbox`.
 *
 * Every refusal throws {@link SandboxError} with a closed `code` and one
 * plain sentence in `message`.
 */

/** The wire version. */
export const SANDBOX_API_VERSION = 1;
/** The app token's environment variable. */
export const APP_TOKEN_ENV = "SUPERBASED_APP_TOKEN";
/** The machine's sandbox routes. */
export const SANDBOX_LOCAL_PREFIX = "/api/sdk/sandbox";
/** The organization's sandbox routes. */
export const SANDBOX_ONLINE_PREFIX = "/v1/sdk/sandbox";
/** Where an app asks the machine for a token. */
export const APP_TOKEN_PATH = "/api/sdk/app-token";
/** The scope an app token needs for sandboxes. */
export const SANDBOX_SCOPE = "sdk:sandbox";

/** A refused or failed sandbox call. `status` is 0 for a stream's error event or a transport failure. */
export class SandboxError extends Error {
  readonly code: string;
  readonly status: number;
  constructor(code: string, status: number, message: string) {
    super(message);
    this.name = "SandboxError";
    this.code = code;
    this.status = status;
  }
}

/** Where and how sandbox calls go. */
export interface SandboxClientOptions {
  /** `local` (the machine's node, the default) or `online` (the organization). */
  target?: "local" | "online";
  /** The node's URL (default `SUPERBASED_NODE_URL`, else http://127.0.0.1:8081). */
  nodeUrl?: string;
  /** The app token (default `SUPERBASED_APP_TOKEN`). */
  appToken?: string;
  /** Online: the organization's URL (default `SUPERBASED_ORG_URL`). */
  orgUrl?: string;
  /** Online: an SDK key holding `sdk:sandbox` (default `SUPERBASED_API_KEY`). */
  apiKey?: string;
  /** Per-call timeout for calls that are not runs, in ms (default 120000: a cold box can take a while). */
  timeoutMs?: number;
  /** A fetch to use (tests). */
  fetch?: typeof fetch;
}

/** What a box is asked for. Every field is optional; an absent one is not sent. */
export interface CreateOptions {
  /** A profile kept on the backend (default: its default profile). */
  profile?: string;
  /** The weakest isolation the app accepts: `process`, `container`, `userspace_kernel` or `hw_vm`. */
  minIsolation?: string;
  /** `none` (the default) or `internet`. */
  network?: "none" | "internet";
  /** The box's lifetime in seconds (default 600; 60 to 3600). */
  ttl?: number;
  /** The app's run (labels the box). */
  runId?: string;
}

/** A box as the node created it. */
export interface BoxInfo {
  id: string;
  profile: string;
  isolation: string;
  network: string;
  expiresAt: string;
  runId: string;
  backend: string;
}

/** One file to write: text in `content`, or bytes. Paths are relative to the box's workspace. */
export interface FileToWrite {
  path: string;
  content?: string | Uint8Array;
  mode?: number;
}

/** A command (argv) or code in a runtime (`python`, `node`, `bash`, `sh`; default `python`). */
export type RunCommand = string[] | { code: string; runtime?: string };

/** The limits an app may lower. */
export interface SandboxLimits {
  wallMs?: number;
  outputBytes?: number;
}

/** How a run goes. */
export interface RunOptions {
  stream?: boolean;
  limits?: SandboxLimits;
}

/** What a run ended with. */
export interface RunResult {
  exitCode: number;
  /** `ok`, `error`, `timeout`, `killed` or `refused`. */
  outcome: string;
  stdout: string;
  stderr: string;
  stdoutTruncated: boolean;
  stderrTruncated: boolean;
  /** The limits the run was held to (wire names: wall_ms, output_bytes). */
  granted: Record<string, number>;
  /** What was measured (wire names). */
  used: Record<string, number>;
  execId: string;
  detail: string;
}

/** One event of a streamed run. */
export interface RunEvent {
  type: "stdout" | "stderr" | "exit";
  data: string;
  /** Set on the exit event. */
  result?: RunResult;
}

/** A streamed run: iterate its events; `result` settles with the exit. */
export interface RunStream extends AsyncIterable<RunEvent> {
  readonly result: Promise<RunResult>;
}

/** What a file read gives back. */
export interface FileContent {
  bytes: Uint8Array;
  truncated: boolean;
  /** The bytes as UTF-8 text. */
  text(): string;
}

/** A pending app token, shown once. */
export interface AppTokenRequest {
  appId: string;
  token: string;
  status: string;
}

/** The one-shot run's options. */
export interface RunCodeOptions extends CreateOptions {
  runtime?: string;
  files?: FileToWrite[];
  limits?: SandboxLimits;
}

type Json = Record<string, unknown>;

const env = (k: string): string => ((typeof process !== "undefined" ? process.env[k] : undefined) ?? "").trim();
const trimSlash = (u: string) => u.replace(/\/+$/, "");
const str = (v: unknown): string => (typeof v === "string" ? v : "");
const num = (v: unknown): number => (typeof v === "number" ? v : 0);
const numMap = (v: unknown): Record<string, number> => {
  const out: Record<string, number> = {};
  if (v && typeof v === "object") for (const [k, x] of Object.entries(v as Json)) if (typeof x === "number") out[k] = x;
  return out;
};

function b64(bytes: Uint8Array): string {
  return Buffer.from(bytes).toString("base64");
}

/** The wire body of one file. */
function fileWire(f: FileToWrite): Json {
  const out: Json = { path: f.path };
  if (f.content instanceof Uint8Array) out.content_b64 = b64(f.content);
  else if (f.content !== undefined) out.content = f.content;
  if (f.mode !== undefined) out.mode = f.mode;
  return out;
}

function limitsWire(l?: SandboxLimits): Json | undefined {
  if (!l) return undefined;
  const out: Json = {};
  if (l.wallMs !== undefined) out.wall_ms = l.wallMs;
  if (l.outputBytes !== undefined) out.output_bytes = l.outputBytes;
  return Object.keys(out).length ? out : undefined;
}

function createWire(o: CreateOptions): Json {
  const out: Json = {};
  if (o.profile !== undefined) out.profile = o.profile;
  if (o.minIsolation !== undefined) out.min_isolation = o.minIsolation;
  if (o.network !== undefined) out.network = o.network;
  if (o.ttl !== undefined) out.ttl_seconds = o.ttl;
  if (o.runId !== undefined) out.run_id = o.runId;
  return out;
}

/** A run result from its wire shape. */
export function parseRunResult(v: unknown): RunResult {
  const r = (v ?? {}) as Json;
  return {
    exitCode: num(r.exit_code),
    outcome: str(r.outcome),
    stdout: str(r.stdout),
    stderr: str(r.stderr),
    stdoutTruncated: r.stdout_truncated === true,
    stderrTruncated: r.stderr_truncated === true,
    granted: numMap(r.granted),
    used: numMap(r.used),
    execId: str(r.exec_id),
    detail: str(r.detail),
  };
}

function parseBox(v: unknown): BoxInfo {
  const b = (v ?? {}) as Json;
  return {
    id: str(b.id),
    profile: str(b.profile),
    isolation: str(b.isolation),
    network: str(b.network),
    expiresAt: str(b.expires_at),
    runId: str(b.run_id),
    backend: str(b.backend),
  };
}

/** The error of a non-2xx answer. */
function answerError(status: number, text: string): SandboxError {
  try {
    const b = JSON.parse(text) as Json;
    if (b && typeof b.error === "string") return new SandboxError(b.error, status, str(b.message));
  } catch {
    // not the envelope
  }
  return new SandboxError(`http_${status}`, status, text.trim().slice(0, 500));
}

/** A sandbox client over one target. */
export class SandboxClient {
  private readonly opts: SandboxClientOptions;
  constructor(opts: SandboxClientOptions = {}) {
    this.opts = opts;
  }

  private target(): { base: string; prefix: string; auth: string } {
    const o = this.opts;
    if (o.target === "online") {
      const org = trimSlash(o.orgUrl ?? env("SUPERBASED_ORG_URL"));
      const key = o.apiKey ?? env("SUPERBASED_API_KEY");
      if (!org || !key) throw new SandboxError("no_target", 0, "Online sandboxes need SUPERBASED_ORG_URL and an SDK key with the sdk:sandbox scope.");
      return { base: org, prefix: SANDBOX_ONLINE_PREFIX, auth: key };
    }
    const node = trimSlash(o.nodeUrl ?? (env("SUPERBASED_NODE_URL") || "http://127.0.0.1:8081"));
    return { base: node, prefix: SANDBOX_LOCAL_PREFIX, auth: o.appToken ?? env(APP_TOKEN_ENV) };
  }

  private fetchFn(): typeof fetch {
    return this.opts.fetch ?? fetch;
  }

  /** One request; answers the raw response (2xx) or throws SandboxError. */
  private async send(method: string, path: string, body?: Json, opts: { auth?: boolean; base?: string; timeoutMs?: number; signal?: AbortSignal } = {}): Promise<Response> {
    const t = this.target();
    const headers: Record<string, string> = { Accept: "application/json" };
    if (opts.auth !== false) {
      if (!t.auth) throw new SandboxError("unauthorized", 0, `This call needs an app token: ask for one with requestAppToken() and set ${APP_TOKEN_ENV} once a person approved it.`);
      headers.Authorization = `Bearer ${t.auth}`;
    }
    let payload: string | undefined;
    if (body !== undefined) {
      headers["Content-Type"] = "application/json";
      payload = JSON.stringify(body);
    }
    const ctl = new AbortController();
    const ms = opts.timeoutMs ?? this.opts.timeoutMs ?? 120_000;
    const timer = ms > 0 ? setTimeout(() => ctl.abort(), ms) : undefined;
    const onAbort = () => ctl.abort();
    opts.signal?.addEventListener("abort", onAbort);
    let resp: Response;
    try {
      resp = await this.fetchFn()((opts.base ?? t.base) + path, { method, headers, body: payload, signal: ctl.signal, redirect: "manual" });
    } catch (err) {
      throw new SandboxError(ctl.signal.aborted ? "timeout" : "transport", 0, `The sandbox call did not get an answer: ${String(err)}`);
    } finally {
      if (timer) clearTimeout(timer);
      opts.signal?.removeEventListener("abort", onAbort);
    }
    if (resp.status < 200 || resp.status >= 300) throw answerError(resp.status, await resp.text());
    return resp;
  }

  private async json(method: string, path: string, body?: Json, opts: { auth?: boolean; base?: string; timeoutMs?: number } = {}): Promise<Json> {
    const resp = await this.send(method, path, body, opts);
    const text = await resp.text();
    try {
      return (JSON.parse(text) ?? {}) as Json;
    } catch {
      throw new SandboxError("bad_answer", resp.status, "The sandbox answer is not JSON.");
    }
  }

  private p(path: string): string {
    return this.target().prefix + path;
  }

  /** Asks the machine for an app token (shown once; a person approves it on the dashboard). */
  async requestAppToken(name: string): Promise<AppTokenRequest> {
    const node = trimSlash(this.opts.nodeUrl ?? (env("SUPERBASED_NODE_URL") || "http://127.0.0.1:8081"));
    const b = await this.json("POST", APP_TOKEN_PATH, { name, scopes: [SANDBOX_SCOPE] }, { auth: false, base: node });
    return { appId: str(b.app_id), token: str(b.token), status: str(b.status) };
  }

  /** Where this app stands: its status, quota and usage (the node's answer). */
  async status(): Promise<Json> {
    return this.json("GET", this.p("/status"));
  }

  /** Creates a box. */
  async create(opts: CreateOptions = {}): Promise<Box> {
    const b = await this.json("POST", this.p("/boxes"), createWire(opts));
    return new Box(this, parseBox(b.box));
  }

  /** A handle on a box created earlier (by id). */
  box(id: string): Box {
    return new Box(this, { id, profile: "", isolation: "", network: "", expiresAt: "", runId: "", backend: "" });
  }

  /** Runs one piece of code in a one-shot box (created, used and deleted by the node). */
  async runCode(code: string, opts: RunCodeOptions = {}): Promise<RunResult> {
    const body: Json = { code };
    if (opts.runtime !== undefined) body.runtime = opts.runtime;
    Object.assign(body, createWire(opts));
    if (opts.files?.length) body.files = opts.files.map(fileWire);
    const lim = limitsWire(opts.limits);
    if (lim) body.limits = lim;
    const b = await this.json("POST", this.p("/run"), body, { timeoutMs: 0 });
    return parseRunResult(b.result);
  }

  /** @internal */
  async _writeFiles(id: string, files: FileToWrite[]): Promise<number> {
    const b = await this.json("PUT", this.p(`/boxes/${encodeURIComponent(id)}/files`), { files: files.map(fileWire) });
    return num(b.written);
  }

  /** @internal */
  async _readFile(id: string, path: string, max?: number): Promise<FileContent> {
    const q = new URLSearchParams({ path });
    if (max !== undefined) q.set("max", String(max));
    const b = await this.json("GET", this.p(`/boxes/${encodeURIComponent(id)}/files?${q.toString()}`));
    const bytes = new Uint8Array(Buffer.from(str(b.content_b64), "base64"));
    return { bytes, truncated: b.truncated === true, text: () => new TextDecoder().decode(bytes) };
  }

  /** @internal */
  async _stop(id: string): Promise<boolean> {
    const b = await this.json("DELETE", this.p(`/boxes/${encodeURIComponent(id)}`));
    return b.deleted === true;
  }

  /** @internal */
  _execBody(cmd: RunCommand, opts: RunOptions): Json {
    const body: Json = Array.isArray(cmd) ? { argv: cmd } : { code: cmd.code, ...(cmd.runtime !== undefined ? { runtime: cmd.runtime } : {}) };
    if (opts.stream) body.stream = true;
    const lim = limitsWire(opts.limits);
    if (lim) body.limits = lim;
    return body;
  }

  /** @internal */
  async _runWhole(id: string, cmd: RunCommand, opts: RunOptions): Promise<RunResult> {
    const b = await this.json("POST", this.p(`/boxes/${encodeURIComponent(id)}/exec`), this._execBody(cmd, opts), { timeoutMs: 0 });
    return parseRunResult(b.result);
  }

  /** @internal */
  async *_runStream(id: string, cmd: RunCommand, opts: RunOptions, done: (r: RunResult) => void, fail: (e: unknown) => void): AsyncGenerator<RunEvent> {
    try {
      const resp = await this.send("POST", this.p(`/boxes/${encodeURIComponent(id)}/exec`), this._execBody(cmd, { ...opts, stream: true }), { timeoutMs: 0 });
      if (!resp.body) throw new SandboxError("bad_answer", resp.status, "The stream had no body.");
      const reader = resp.body.getReader();
      const dec = new TextDecoder();
      let buf = "";
      let out = "";
      let err = "";
      for (;;) {
        const { value, done: end } = await reader.read();
        if (value) buf += dec.decode(value, { stream: true });
        let nl: number;
        while ((nl = buf.indexOf("\n")) >= 0) {
          const line = buf.slice(0, nl).trim();
          buf = buf.slice(nl + 1);
          if (!line) continue;
          const ev = JSON.parse(line) as Json;
          const type = str(ev.type);
          if (type === "stdout" || type === "stderr") {
            if (type === "stdout") out += str(ev.data);
            else err += str(ev.data);
            yield { type, data: str(ev.data) };
          } else if (type === "exit") {
            const r = parseRunResult(ev.result);
            if (!r.stdout) r.stdout = out;
            if (!r.stderr) r.stderr = err;
            done(r);
            yield { type: "exit", data: "", result: r };
            return;
          } else if (type === "error") {
            throw new SandboxError(str(ev.error) || "error", 0, str(ev.message));
          }
        }
        if (end) break;
      }
      throw new SandboxError("stream_ended", 0, "The run's stream ended before its exit.");
    } catch (e) {
      fail(e);
      throw e;
    }
  }
}

/** A box: write files, run, read files, stop. */
export class Box {
  readonly info: BoxInfo;
  private readonly client: SandboxClient;
  constructor(client: SandboxClient, info: BoxInfo) {
    this.client = client;
    this.info = info;
  }

  /** The box's id. */
  get id(): string {
    return this.info.id;
  }

  /** Writes files into the box's workspace; answers how many were written. */
  writeFiles(files: FileToWrite[]): Promise<number> {
    return this.client._writeFiles(this.id, files);
  }

  /** Reads a file out of the box (at most `max` bytes). */
  readFile(path: string, max?: number): Promise<FileContent> {
    return this.client._readFile(this.id, path, max);
  }

  /** Runs a command or code: the whole result, or with `stream: true` its events as they come. */
  run(cmd: RunCommand, opts?: RunOptions & { stream?: false }): Promise<RunResult>;
  run(cmd: RunCommand, opts: RunOptions & { stream: true }): RunStream;
  run(cmd: RunCommand, opts: RunOptions = {}): Promise<RunResult> | RunStream {
    if (!opts.stream) return this.client._runWhole(this.id, cmd, opts);
    let resolve!: (r: RunResult) => void;
    let reject!: (e: unknown) => void;
    const result = new Promise<RunResult>((res, rej) => {
      resolve = res;
      reject = rej;
    });
    result.catch(() => undefined);
    const gen = this.client._runStream(this.id, cmd, opts, resolve, reject);
    return { result, [Symbol.asyncIterator]: () => gen };
  }

  /** Deletes the box. */
  stop(): Promise<boolean> {
    return this.client._stop(this.id);
  }
}

let defaultClient: SandboxClient | null = null;
function client(): SandboxClient {
  defaultClient ??= new SandboxClient();
  return defaultClient;
}

/**
 * The default sandbox client (the machine's node, the token from
 * `SUPERBASED_APP_TOKEN`). `sandbox.with({...})` gives one with other options.
 */
export const sandbox = {
  create: (opts: CreateOptions = {}) => client().create(opts),
  runCode: (code: string, opts: RunCodeOptions = {}) => client().runCode(code, opts),
  status: () => client().status(),
  box: (id: string) => client().box(id),
  requestAppToken: (name: string) => client().requestAppToken(name),
  with: (opts: SandboxClientOptions) => new SandboxClient(opts),
};

/** Asks the machine for an app token (see {@link SandboxClient.requestAppToken}). */
export function requestAppToken(name: string, opts: SandboxClientOptions = {}): Promise<AppTokenRequest> {
  return new SandboxClient(opts).requestAppToken(name);
}

/** @internal tests: forget the default client. */
export function _resetSandboxForTests(): void {
  defaultClient = null;
}
