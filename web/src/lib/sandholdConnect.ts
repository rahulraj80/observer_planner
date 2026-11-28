// sandholdConnect.ts is the pure half of the SandHold card's Connect and
// Disconnect buttons (components/SandholdConnect.tsx): the sign-in's states
// as the daemon names them (cmd/observer/sandbox_sandhold_connect_routes.go),
// what the card says in each (one table row per state), and the request
// bodies. No fetching here.

/** Where the daemon's sign-in stands (GET /api/terminal/sandbox/sandhold/connect). */
export type SandholdFlow = {
  state: string;
  node?: string;
  defaulted?: boolean;
  user_code?: string;
  page?: string;
  same_node?: boolean;
  open_page?: boolean;
  expires_at?: string;
  offer?: string[];
  message?: string;
  fix?: string;
  notes?: string[];
};

/** How the card shows one state of the sign-in. */
export type FlowRow = {
  state: string;
  /** The sign-in is still going: the card polls and offers Stop. */
  running: boolean;
  /** The card shows the code and the approval page. */
  showCode: boolean;
  /** The card's heading for the state ("" for none). */
  title: string;
  /** "warn" for an end that kept nothing. */
  tone: "" | "warn" | "ok";
};

/** The states, as the daemon names them (sandholdFlow* in Go). */
export const FLOW_ROWS: FlowRow[] = [
  { state: "idle", running: false, showCode: false, title: "", tone: "" },
  { state: "starting", running: true, showCode: false, title: "Asking the node for a sign-in code", tone: "" },
  { state: "waiting", running: true, showCode: true, title: "Approve this machine in the page that opened", tone: "" },
  { state: "connected", running: false, showCode: false, title: "Connected", tone: "ok" },
  { state: "denied", running: false, showCode: false, title: "Not connected", tone: "warn" },
  { state: "expired", running: false, showCode: false, title: "Not connected", tone: "warn" },
  { state: "cancelled", running: false, showCode: false, title: "Not connected", tone: "warn" },
  { state: "no_sign_in", running: false, showCode: false, title: "Not connected", tone: "warn" },
  { state: "failed", running: false, showCode: false, title: "Not connected", tone: "warn" },
];

/** flowRow is the row for a state; an unknown state reads as failed. */
export function flowRow(state: string | undefined): FlowRow {
  return FLOW_ROWS.find((r) => r.state === (state || "idle")) ?? FLOW_ROWS[FLOW_ROWS.length - 1];
}

/** How often the card asks where the sign-in stands. */
export const FLOW_POLL_MS = 2_000;

/** connectBody is a connect's body: the node typed, or none. */
export function connectBody(node: string): string {
  const n = node.trim();
  return JSON.stringify(n ? { node: n } : {});
}

/**
 * nodeAddressProblem is what is wrong with a typed node address before it is
 * sent ("" when nothing): the daemon checks it again.
 */
export function nodeAddressProblem(node: string): string {
  const n = node.trim();
  if (!n) return "";
  if (!/^https?:\/\/[^\s/]+/.test(n)) return "Type the node's address, starting with https://";
  return "";
}

/** minutesLeft is the whole minutes until iso (0 once past or unknown). */
export function minutesLeft(iso: string | undefined, now: number): number {
  if (!iso) return 0;
  const t = Date.parse(iso);
  if (Number.isNaN(t)) return 0;
  return Math.max(0, Math.ceil((t - now) / 60_000));
}

/** flowFromError reads the sign-in out of a refusal's body (a 409 or 422 carries it). */
export function flowFromError(body: string): { flow: SandholdFlow | null; error: string; fix?: string; code?: string } {
  try {
    const b = JSON.parse(body) as Record<string, unknown>;
    const flow =
      (b.connect as SandholdFlow | undefined) ?? (typeof b.state === "string" ? (b as unknown as SandholdFlow) : null);
    const error = typeof b.error === "string" ? b.error : flow?.message || "The daemon refused.";
    const fix = typeof b.fix === "string" ? b.fix : flow?.fix;
    const code = typeof b.code === "string" ? b.code : undefined;
    return { flow, error, fix, code };
  } catch {
    return { flow: null, error: body.trim() || "The daemon refused." };
  }
}

/** What the Connect buttons read from GET /api/terminal/sandbox/sandhold. */
export type SandholdConnectPlace = {
  connected: boolean;
  node?: string;
  /** "key", "org" or "env" (SANDHOLD_API_KEY in the daemon's environment). */
  via?: string;
  confirm_token: string;
  default_node?: string;
  /** This machine can connect as an enrolled member of the Observer org. */
  org_connect?: boolean;
  org_node?: string;
  /** The sign-in in progress, when one runs. */
  connect?: SandholdFlow;
};
