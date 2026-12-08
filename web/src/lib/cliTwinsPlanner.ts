// cliTwinsPlanner.ts - the web twins of this fork's own CLI verbs (T23d, Rahul
// 2026-12-07: "anything that we do on console, we should also be able to do
// via the web UI"). The routes run the verb's own function (cmd/observer
// cliparity_routes_planner.go, cliparity_routes_demoseed.go) or are the
// dashboard routes the briefing and report verbs already call. All writes
// carry the confirm token (postTwin). No route here takes or returns an API
// key.

import { fetchJSON } from "@/lib/api";
import { postTwin } from "@/lib/cliTwins";

// ---- routes (spelled out: the parity test scans for these literals) ----

/** GET: `observer llm list`. */
export const LLM_CONNECTIONS_PATH = "/api/config/llm/connections";
/** POST {}: `observer llm setup` (keyless loopback servers only). */
export const LLM_SETUP_PATH = "/api/config/llm/setup";
/** POST {id}: `observer llm remove <id>`. */
export const LLM_REMOVE_PATH = "/api/config/llm/remove";

/** GET: `observer kinds stats`. */
export const KINDS_STATS_PATH = "/api/kinds/stats";
/** POST {since, batch, dry_run}: `observer kinds backfill`. */
export const KINDS_BACKFILL_PATH = "/api/kinds/backfill";

/** POST {days, future, users, confirm}: `observer demoseed`. */
export const DEMO_SEED_PATH = "/api/demo/seed";

/** GET ?days: `observer report latency`. */
export const REPORT_LATENCY_PATH = "/api/reports/latency";
/** GET ?days: `observer report errors`. */
export const REPORT_ERRORS_PATH = "/api/reports/errors";
/** GET ?days: `observer report cache`. */
export const REPORT_CACHE_PATH = "/api/reports/cache";

/** POST {question, date}: `observer briefing ask`. */
export const BRIEFING_ASK_PATH = "/api/briefing/ask";
/** POST {question, window, project}: `observer briefing ask-past`. */
export const BRIEFING_ASK_PAST_PATH = "/api/briefing/ask-past";
/** POST {window, project}: `observer briefing coaching`. */
export const BRIEFING_COACHING_PATH = "/api/briefing/coaching";
/** POST {window, project}: `observer briefing diagnose`. */
export const BRIEFING_DIAGNOSE_PATH = "/api/briefing/diagnose";
/** POST {date, window, project}: `observer briefing triage`. */
export const BRIEFING_TRIAGE_PATH = "/api/briefing/triage";
/** GET ?date&window: `observer briefing opportunities`. */
export const BRIEFING_OPPORTUNITIES_PATH = "/api/briefing/opportunities";
/** GET ?limit: `observer briefing ledger`. */
export const BRIEFING_LEDGER_PATH = "/api/briefing/cta/ledger";

/** GET: `observer briefing session <id>`. */
export function briefingSessionPath(id: string): string {
  return `/api/briefing/session/${encodeURIComponent(id)}`;
}

// ---- shapes ----

export type LLMConnRow = {
  id: string;
  name: string;
  kind: string;
  enabled: boolean;
  default_model: string;
  roles: string[];
  base_url: string;
  remote: boolean;
  inert: boolean;
  has_key_ref: boolean;
};

export type LLMConnectionsReply = { connections: LLMConnRow[]; config: string };

export type LLMSetupReply = {
  found: string[];
  added: { id: string; label: string; base_url: string; default_model: string }[];
  existing: string[];
  saved: boolean;
};

export type KindsStatsReply = { total: number; by_kind: { kind: string; count: number }[] };

export type KindsBackfillReply = { scanned: number; updated: number; dry_run: boolean };

export type DemoSeedReply = {
  days: number;
  future_days: number;
  users: number;
  projects: number;
  sessions: number;
  api_turns: number;
  token_events: number;
  actions: number;
  router_decisions: number;
  estimated_cost_usd: number;
};

export type LatencyCell = {
  kind: string;
  model: string;
  provider: string;
  turns: number;
  cost_usd: number;
  error_rate: number;
  ttft_p50_ms: number;
  ttft_p95_ms: number;
  total_p50_ms: number;
  total_p95_ms: number;
};
export type LatencyReport = { days: number; cells: LatencyCell[] | null; method_note: string };

export type ErrorsItem = {
  kind: string;
  model: string;
  provider: string;
  turns: number;
  error_count: number;
  error_rate: number;
  cost_usd: number;
};
export type ErrorsReport = {
  days: number;
  items: ErrorsItem[] | null;
  error_classes: { error_class: string; count: number }[] | null;
  summary: { turns: number; error_count: number; error_rate: number };
  method_note: string;
};

export type CacheCell = {
  model: string;
  provider: string;
  turns: number;
  savings_usd: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
};
export type CacheReport = {
  days: number;
  by_model: CacheCell[] | null;
  summary: { turns: number; savings_usd: number; cache_read_tokens: number };
  method_note: string;
};

/** The answer an LLM briefing surface returns (llmrun.AskResult plus context). */
export type BriefingAnswer = {
  answer: string;
  model?: string;
  connection_name?: string;
  latency_ms?: number;
  retrieved?: number;
  patterns?: number;
  rules?: number;
  window_days?: number;
};

export type DiagnoseReply = {
  window_days: number;
  patterns: number;
  diagnoses: {
    index: number;
    category: string;
    tool?: string;
    model?: string;
    occurrences: number;
    sessions: number;
    days: number;
    diagnosis: string;
    next_step: string;
  }[];
  model?: string;
};

export type TriageOpportunity = { dedup_key: string; title: string; savings_usd?: number };

export type TriageReply = {
  date: string;
  window_days: number;
  opportunities: TriageOpportunity[];
  groups?: { label: string; keys: string[] }[];
  summary?: string;
  model?: string;
};

export type OpportunitiesReply = { date: string; opportunities: TriageOpportunity[] };

export type LedgerEvent = {
  time: string;
  kind: string;
  section: string;
  key: string;
  from: string;
  to: string;
  dedup_key?: string;
  title?: string;
};
export type LedgerReply = { events: LedgerEvent[]; skipped: number; path: string };

// ---- calls ----

export const llmSetup = () => postTwin<LLMSetupReply>(LLM_SETUP_PATH, {});
export const llmRemove = (id: string) => postTwin<{ removed: string }>(LLM_REMOVE_PATH, { id });
export const kindsBackfill = (body: { since?: string; batch?: number; dry_run: boolean }) =>
  postTwin<KindsBackfillReply>(KINDS_BACKFILL_PATH, body);
export const demoSeed = (body: { days: number; future: number; users: number }) =>
  postTwin<DemoSeedReply>(DEMO_SEED_PATH, { ...body, confirm: true });

function postBriefing<T>(path: string, body: Record<string, string>): Promise<T> {
  return fetchJSON<T>(path, undefined, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

export const briefingAsk = (question: string, date: string) =>
  postBriefing<BriefingAnswer>(BRIEFING_ASK_PATH, { question, date });
export const briefingAskPast = (question: string, window: string) =>
  postBriefing<BriefingAnswer>(BRIEFING_ASK_PAST_PATH, { question, window });
export const briefingCoaching = (window: string) => postBriefing<BriefingAnswer>(BRIEFING_COACHING_PATH, { window });
export const briefingDiagnose = (window: string) => postBriefing<DiagnoseReply>(BRIEFING_DIAGNOSE_PATH, { window });
export const briefingTriage = (date: string, window: string) =>
  postBriefing<TriageReply>(BRIEFING_TRIAGE_PATH, { date, window });

/** ledgerWords says what one ledger event did, in one line. */
export function ledgerWords(e: LedgerEvent): string {
  const where = e.section && e.key ? `[${e.section}].${e.key}` : e.title || e.dedup_key || "";
  const change = e.from || e.to ? ` ${e.from || "(unset)"} -> ${e.to || "(unset)"}` : "";
  return `${e.kind || "change"} ${where}${change}`.trim();
}

/** fmtMs prints a latency in ms or s. */
export function fmtMs(ms: number): string {
  if (!ms) return "-";
  return ms >= 1000 ? `${(ms / 1000).toFixed(1)} s` : `${Math.round(ms)} ms`;
}
