// approvals.ts is the pure half of the Approvals page (pages/Approvals.tsx;
// approvals plan docs/plans/approvals-inbox-plan-2026-12-15.md 4): the shapes
// GET /api/approvals answers (internal/intelligence/dashboard/
// approvals_routes.go), the vocabulary of actions and spans, and what to show
// of an approved request's answer. No fetching here. Every decision is also
// `observer approvals ...` on the command line (web/CLI parity, plan 8).

/** One field a held request is bound to; warn marks one to look at twice. */
export type ApprovalDetail = { label: string; value: string; warn?: boolean };

/** A span an Allow takes (internal/approvals Spans). */
export type ApprovalSpan = { id: SpanId; label: string };
export type SpanId = "once" | "1h" | "8h" | "7d" | "project" | "always";

/** One request waiting for the person (a held action). */
export type ApprovalItem = {
  id: string;
  short: string;
  kind: "held";
  kind_id?: string;
  kind_label: string;
  what: string;
  subject?: string;
  project?: string;
  details: ApprovalDetail[];
  front: string;
  initiator: string;
  parent_session_id?: string;
  created_at: string;
  expires_at: string;
  state: string;
  state_label: string;
  spans: ApprovalSpan[];
  spans_note?: string;
  commands: Record<string, string>;
};

/** One exception the person made. */
export type ApprovalException = {
  id: string;
  short: string;
  kind: string;
  kind_label: string;
  subject: string;
  project?: string;
  span: SpanId;
  span_label: string;
  created_at: string;
  until?: string;
  request_id: string;
  decided_by: string;
  via: string;
  uses: number;
  last_used?: string;
  removed_at?: string;
  active: boolean;
  command: string;
};

/** One History row. */
export type ApprovalRecord = {
  id: string;
  short: string;
  kind: string;
  kind_label: string;
  subject?: string;
  project?: string;
  what: string;
  details?: ApprovalDetail[];
  agent?: string;
  state: string;
  state_label: string;
  opened_at: string;
  closed_at?: string;
  decided_by?: string;
  via?: string;
  span?: string;
  exception_id?: string;
  result_status?: number;
};

/** Who reads the page and whether they may decide. */
export type ApprovalViewer = {
  can_decide: boolean;
  opened_by_agent: boolean;
  unverified: boolean;
  reason?: string;
  can_open_browser: boolean;
};

/** GET /api/approvals. */
export type ApprovalsView = {
  viewer: ApprovalViewer;
  waiting: ApprovalItem[];
  exceptions: ApprovalException[];
  history: ApprovalRecord[];
  spans: ApprovalSpan[];
  holds_enabled: boolean;
};

/** What an approve answers (the approved request's own answer included). */
export type ApproveAnswer = {
  state: string;
  state_label: string;
  request: ApprovalItem;
  exception?: ApprovalException;
  result?: { status: number; content_type?: string; body?: unknown; text?: string };
};

/** The page's tabs. */
export type ApprovalsTab = "waiting" | "exceptions" | "history";
export const APPROVALS_TABS: readonly ApprovalsTab[] = ["waiting", "exceptions", "history"];

/** tabFrom reads ?tab= (an unknown or missing tab is Waiting). */
export function tabFrom(v: string | null): ApprovalsTab {
  return (APPROVALS_TABS as readonly string[]).includes(v ?? "") ? (v as ApprovalsTab) : "waiting";
}

/**
 * ACTION_LABELS is the one vocabulary of the page's buttons (plan 2): a
 * button label outside it fails approvals.test.ts.
 */
export const ACTION_LABELS = {
  approve: "Approve",
  reject: "Reject",
  dismiss: "Dismiss",
  remove: "Remove",
  open: "Open in my browser",
  copy: "Copy command",
} as const;

/** BANNER is the words a browser an agent started reads (plan 3.4). */
export const AGENT_BROWSER_BANNER = "This browser was opened by an AI agent, so it can look but not decide.";

/** approveLabel is the primary button's words for a span. */
export function approveLabel(span: SpanId): string {
  switch (span) {
    case "once":
      return "Approve once";
    case "project":
      return "Approve for this project";
    case "always":
      return "Approve always";
    default:
      return `Approve for ${span.replace("h", " h").replace("d", " days")}`;
  }
}

/** approveCommand is the terminal line for an approve with a span. */
export function approveCommand(item: Pick<ApprovalItem, "short">, span: SpanId): string {
  return `observer approvals approve ${item.short}` + (span === "once" ? "" : ` --for ${span}`);
}

/** matchesItem says whether ?item= names this request (its id or a prefix of 6+). */
export function matchesItem(id: string, wanted: string | null): boolean {
  if (!wanted) return false;
  const w = wanted.trim().toLowerCase();
  if (w === id) return true;
  const rest = w.replace(/^h-/, "");
  return w.startsWith("h-") && rest.length >= 6 && id.startsWith(w);
}

/** A link or code from an approved request's answer, shown to the person. */
export type ResultLine = { label: string; href?: string; text?: string };

/**
 * resultLines picks what the person needs from an approved request's answer:
 * a sign-in page and its code (Connect to SandHold), a link it opened, its
 * message; an answer of 400 or more says it failed. Only http(s) links are
 * offered.
 */
export function resultLines(a: ApproveAnswer["result"] | undefined): ResultLine[] {
  if (!a) return [];
  const out: ResultLine[] = [];
  const b = (a.body && typeof a.body === "object" ? a.body : {}) as Record<string, unknown>;
  const s = (k: string) => (typeof b[k] === "string" ? (b[k] as string) : "");
  const link = (label: string, v: string) => {
    if (/^https?:\/\//i.test(v)) out.push({ label, href: v });
  };
  if (a.status >= 400) {
    out.push({ label: "It failed when it ran", text: s("error") || a.text || `HTTP ${a.status}` });
    if (s("fix")) out.push({ label: "What to do", text: s("fix") });
    return out;
  }
  link("Approve this machine on the node's page", s("page"));
  if (s("user_code")) out.push({ label: "The page must show this code", text: s("user_code") });
  link("Open", s("url"));
  const msg = b.message;
  if (typeof msg === "string" && msg) out.push({ label: "Said", text: msg });
  if (Array.isArray(msg)) out.push({ label: "Said", text: msg.filter((m) => typeof m === "string").join(" ") });
  if (out.length === 0) out.push({ label: "Done", text: "It ran as it was asked." });
  return out;
}

/** untilText is an exception's end in words. */
export function untilText(e: Pick<ApprovalException, "until" | "removed_at" | "active">): string {
  if (e.removed_at) return "Removed";
  if (!e.until) return "Until you remove it";
  const d = new Date(e.until);
  if (Number.isNaN(d.getTime())) return "";
  return (e.active ? "Until " : "Ended ") + d.toLocaleString();
}

/** heldBody reads a 202 approval_required answer ("" when it is not one). */
export function heldRequestId(body: string): string {
  try {
    const b = JSON.parse(body) as { code?: unknown; request_id?: unknown };
    return b.code === "approval_required" && typeof b.request_id === "string" ? b.request_id : "";
  } catch {
    return "";
  }
}
