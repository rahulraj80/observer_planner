// sdkApps.ts: the wire shapes and words of the Apps card on Terminals >
// Sandboxes (the SDK sandbox facility, owner decision 2026-12-02). The node
// lists the apps that asked for a sandbox token (GET /api/sdk/apps); a person
// approves, denies or revokes each, allows a profile an app asked to run on,
// or records that an app's files leave this machine for the sandbox node
// (cmd/observer/sdk_sandbox_routes.go). Pure, so it is tested without a DOM.

export const SDK_APPS_BASE = "/api/sdk/apps";
/** The ask for the node's default profile. */
export const DEFAULT_PROFILE_KEY = "(default)";

export type SdkAppQuota = { boxes_at_once: number; runs_per_minute: number; box_minutes_per_day: number };

export type SdkApp = {
  id: string;
  name: string;
  scopes: string[];
  status: "pending" | "approved" | "denied" | "revoked" | string;
  requested_at: string;
  decided_at?: string;
  quota: SdkAppQuota;
  profiles_allowed: string[];
  asks: string[];
  open_boxes: number;
  box_minutes_today: number;
  consent_needed: boolean;
};

export type SdkAppsReply = {
  apps: SdkApp[];
  via: string;
  node: string;
  connection_problem: string;
  confirm_token: string;
  data_leaves: boolean;
};

export type SdkAppAction = "approve" | "deny" | "revoke" | "allow" | "consent" | "remove";

/** Which buttons an app shows, in order. */
export function actionsFor(a: SdkApp, dataLeaves: boolean): SdkAppAction[] {
  switch (a.status) {
    case "pending":
      return ["approve", "deny"];
    case "approved":
      return dataLeaves && a.consent_needed ? ["consent", "revoke"] : ["revoke"];
    case "denied":
    case "revoked":
      return ["remove"];
    default:
      return [];
  }
}

/** The request one action sends. */
export function actionRequest(a: SdkApp, act: SdkAppAction, profile = ""): { method: string; path: string; body?: string } {
  const base = `${SDK_APPS_BASE}/${encodeURIComponent(a.id)}`;
  if (act === "remove") return { method: "DELETE", path: base };
  if (act === "allow") return { method: "POST", path: `${base}/allow`, body: JSON.stringify({ profile }) };
  return { method: "POST", path: `${base}/${act}`, body: "{}" };
}

export const ACTION_LABEL: Record<SdkAppAction, string> = {
  approve: "Approve",
  deny: "Deny",
  revoke: "Revoke",
  allow: "Allow",
  consent: "Agree files leave this machine",
  remove: "Remove",
};

/** One line on the app's state. */
export function statusLine(a: SdkApp): string {
  switch (a.status) {
    case "pending":
      return "Waiting for you: approve it to let the app create sandboxes.";
    case "approved": {
      const use = `${a.open_boxes} of ${a.quota.boxes_at_once} boxes open, ${a.box_minutes_today} of ${a.quota.box_minutes_per_day} box-minutes today.`;
      return a.consent_needed ? `Approved, but its runs are refused until you agree that its files leave this machine. ${use}` : `Approved. ${use}`;
    }
    case "denied":
      return "Denied: its token is refused.";
    case "revoked":
      return "Revoked: its token is refused.";
    default:
      return a.status;
  }
}

/** The words above the list on where the app's files go. */
export function dataLeavesNote(r: SdkAppsReply): string {
  if (r.connection_problem) return `The sandbox node cannot be reached: ${r.connection_problem}`;
  if (r.data_leaves) {
    return `This machine reaches ${r.node || "the sandbox node"} with its own key: an app's files and output go to that node. Approving an app records that you agree.`;
  }
  return "This machine reaches the sandbox node through your organization: an app's runs are your organization's compute.";
}

/** The ask's display name. */
export function profileName(p: string): string {
  return p === DEFAULT_PROFILE_KEY || p === "" ? "the default profile" : p;
}
