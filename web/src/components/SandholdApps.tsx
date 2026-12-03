// SandholdApps.tsx is the Apps section of Terminals > Sandboxes (the SDK
// sandbox facility, owner decision 2026-12-02): the apps that asked this
// machine for a sandbox token. A person approves, denies or revokes each,
// allows a profile the first time an app asks to run on it, and agrees that
// an app's files leave the machine when it reaches the sandbox node with its
// own key. An AI agent cannot do these (the daemon and guard rule R-165
// refuse it). The page never sees a token or the node's key.

import { useCallback, useEffect, useRef, useState } from "react";
import { Button, confirmDialog } from "@/components/primitives";
import { ApiError, fetchJSON } from "@/lib/api";
import { fmtRelative } from "@/lib/format";
import { useLivePoll } from "@/lib/useLivePoll";
import {
  ACTION_LABEL,
  actionRequest,
  actionsFor,
  dataLeavesNote,
  profileName,
  SDK_APPS_BASE,
  statusLine,
  type SdkApp,
  type SdkAppAction,
  type SdkAppsReply,
} from "@/lib/sdkApps";

function errorText(e: unknown): string {
  if (e instanceof ApiError) {
    try {
      const b = JSON.parse(e.body) as { message?: string };
      if (b.message) return b.message;
    } catch {
      // not the envelope
    }
  }
  return e instanceof Error ? e.message : String(e);
}

export function SdkAppRow({ app, reply, busy, onAct }: { app: SdkApp; reply: SdkAppsReply; busy: boolean; onAct: (a: SdkApp, act: SdkAppAction, profile?: string) => void }) {
  return (
    <li className="rounded-2 border bg-bg-1 p-2" data-testid="sdk-app">
      <div className="flex flex-wrap items-baseline gap-2">
        <span className="font-medium text-fg-1">{app.name}</span>
        <span className="font-mono text-[11px] text-fg-3">{app.id}</span>
        <span className="text-[11px] text-fg-3">asked {fmtRelative(app.requested_at)}</span>
      </div>
      <p className="mt-0.5 text-[12px] text-fg-2">{statusLine(app)}</p>
      {app.status === "approved" && app.profiles_allowed.length > 0 && (
        <p className="text-[11px] text-fg-3">Allowed on: {app.profiles_allowed.map(profileName).join(", ")}</p>
      )}
      {app.status === "approved" &&
        app.asks.map((p) => (
          <div key={p} className="mt-1 flex flex-wrap items-center gap-2 text-[12px]" data-testid="sdk-app-ask">
            <span className="text-fg-1">It asks to run code on {profileName(p)} for the first time.</span>
            <Button size="sm" disabled={busy} onClick={() => onAct(app, "allow", p)}>
              {ACTION_LABEL.allow}
            </Button>
          </div>
        ))}
      <div className="mt-1 flex flex-wrap gap-1">
        {actionsFor(app, reply.data_leaves).map((act) => (
          <Button key={act} size="sm" disabled={busy} onClick={() => onAct(app, act)}>
            {ACTION_LABEL[act]}
          </Button>
        ))}
      </div>
    </li>
  );
}

export function SandholdAppsView({ reply, busy, err, onAct }: { reply: SdkAppsReply; busy: boolean; err: string; onAct: (a: SdkApp, act: SdkAppAction, profile?: string) => void }) {
  return (
    <div className="space-y-2 text-[12px]" data-testid="sdk-apps">
      <p className="text-[11px] text-fg-3">{dataLeavesNote(reply)}</p>
      {err && (
        <p className="rounded-2 border border-warn/40 bg-bg-2 p-2 text-[11px] text-fg-1" role="alert">
          {err}
        </p>
      )}
      {reply.apps.length === 0 ? (
        <p className="text-fg-3">
          No app has asked yet. An app asks with the SDK&apos;s app token request, then shows up here for you to approve.
        </p>
      ) : (
        <ul className="space-y-1">
          {reply.apps.map((a) => (
            <SdkAppRow key={a.id} app={a} reply={reply} busy={busy} onAct={onAct} />
          ))}
        </ul>
      )}
    </div>
  );
}

export function SandholdApps() {
  const [reply, setReply] = useState<SdkAppsReply | null>(null);
  const [loadErr, setLoadErr] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);

  const load = useCallback(async () => {
    try {
      setReply(await fetchJSON<SdkAppsReply>(SDK_APPS_BASE));
      setLoadErr("");
    } catch (e) {
      setLoadErr(errorText(e));
    }
  }, []);
  useEffect(() => {
    void load();
  }, [load]);
  // Apps ask for a token while this card is open: read again every few seconds
  // while the tab is visible (lib/livePoll), but never under an action in flight.
  const busyRef = useRef(false);
  busyRef.current = busy;
  useLivePoll(load, () => busyRef.current);

  const act = async (a: SdkApp, action: SdkAppAction, profile = "") => {
    if (!reply) return;
    if (action === "revoke" && !(await confirmDialog({ title: `Revoke ${a.name}?`, body: "Its token stops working and its open boxes are deleted.", confirmLabel: "Revoke", tone: "danger" }))) return;
    if (action === "deny" && !(await confirmDialog({ title: `Deny ${a.name}?`, body: "Its token is refused from now on.", confirmLabel: "Deny", tone: "danger" }))) return;
    const req = actionRequest(a, action, profile);
    setBusy(true);
    setErr("");
    try {
      await fetchJSON(req.path, undefined, {
        method: req.method,
        headers: { "Content-Type": "application/json", "X-Observer-Confirm": reply.confirm_token },
        body: req.body,
      });
      await load();
    } catch (e) {
      setErr(errorText(e));
    } finally {
      setBusy(false);
    }
  };

  // A failed read keeps the list that is on screen (a poll must not blank the card);
  // only a card that never read anything says why.
  if (loadErr && !reply) return <p className="text-[11px] text-fg-3">{loadErr}</p>;
  if (!reply) return <p className="text-[11px] text-fg-3">Loading…</p>;
  return <SandholdAppsView reply={reply} busy={busy} err={err || (loadErr ? `Could not refresh the list: ${loadErr}` : "")} onAct={(a, x, p) => void act(a, x, p)} />;
}
