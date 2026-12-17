// SandholdUse.tsx is the SandHold card's Use SandHold and Stop using SandHold
// buttons (Rahul, 2026-11-29: from a fresh install to an agent in a SandHold
// box with clicks only). Use SandHold first lists exactly the settings it
// will change (the daemon's plan: the SandHold component, sandboxed launches,
// sandhold first in the backends, Run in sandbox checked by default) and
// changes them only when the person agrees; Stop using SandHold lists what it
// will put back the same way. Both send the fingerprint of the list shown,
// so a list that went stale is refused rather than applied. The words are
// lib/sandholdUse.ts's.
//
// Shown on the SandHold card (Terminals > Settings > Sandboxes), and in the
// New Terminal dialog beside the SandHold row while it is off
// (SandholdUseFetched reads the place itself). Both routes are person-only:
// the daemon refuses an AI agent's click (403 agent_initiated) and guard
// R-165 denies an agent's POST (SANDHOLD-USE-2).

import { useEffect, useState, type ReactNode } from "react";
import { Button } from "@/components/primitives";
import { ApiError, fetchJSON } from "@/lib/api";
import { useApi } from "@/lib/useApi";
import {
  acceptsLegal,
  accountReq,
  accountText,
  canRegister,
  changeLine,
  keptLines,
  offerUndo,
  offerUse,
  useBody,
  useFootnote,
  useList,
  useRefusal,
  USE_DONE,
  USE_DONE_CONNECTED,
  USE_HEADINGS,
  type SandholdAccount,
  type SandholdUseView,
  type UseMode,
  type UseState,
} from "@/lib/sandholdUse";

const BASE = "/api/terminal/sandbox/sandhold";

/** The place view fields this component reads. */
export type SandholdUsePlace = { confirm_token: string; use?: SandholdUseView };

export function SandholdUse({
  place,
  onChanged,
  compact = false,
  initial,
  next,
  account,
}: {
  place: SandholdUsePlace | null;
  /** Called once a change was made (the place and the probe read again). */
  onChanged?: () => void;
  /** A smaller form (the New Terminal dialog). */
  compact?: boolean;
  /** The first state (tests render each one). */
  initial?: UseState;
  /** What follows a done Use SandHold (the dialog's Connect). */
  next?: ReactNode;
  /** The account the click makes (tests give it; else read when the list opens). */
  account?: SandholdAccount | null;
}) {
  const [st, setSt] = useState<UseState>(initial ?? { phase: "idle", mode: "use" });
  const [acct, setAcct] = useState<SandholdAccount | null>(account ?? null);
  const token = place?.confirm_token ?? "";
  // The list opened: read what the click does about an account (the node's
  // offer and the Terms it accepts), unless a test gave it.
  useEffect(() => {
    if (account !== undefined || st.phase !== "review" || st.mode !== "use" || !token) return;
    let stop = false;
    fetchJSON<SandholdAccount>(`${BASE}/account?fresh=1`, undefined, { headers: { "X-Observer-Confirm": token } })
      .then((a) => {
        if (!stop) setAcct(a);
      })
      .catch(() => {
        // Without it the click makes the settings only; Connect follows.
      });
    return () => {
      stop = true;
    };
  }, [account, st.phase, st.mode, token]);
  const v = place?.use;
  if (!place || !v) return null;
  const textSize = compact ? "text-[11px]" : "text-[12px]";

  const apply = async (mode: UseMode) => {
    const { fingerprint } = useList(v, mode);
    setSt({ phase: "working", mode });
    try {
      const r = await fetchJSON<{ connected?: boolean; message?: string }>(mode === "use" ? `${BASE}/use` : `${BASE}/use/undo`, undefined, {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Observer-Confirm": place.confirm_token },
        body: useBody(fingerprint, mode === "use" ? accountReq(acct) : undefined),
      });
      setSt({ phase: "done", mode, connected: !!r?.connected, message: r?.message });
      onChanged?.();
    } catch (e) {
      const r = e instanceof ApiError ? useRefusal(e.body) : { message: e instanceof Error ? e.message : String(e) };
      // The Terms changed since they were shown: the new ones are shown
      // with the reason, and the next click accepts those.
      if ("account" in r && r.account) setAcct(r.account);
      setSt({ phase: "refused", mode, message: r.message, fix: r.fix });
      // A stale list or nothing left to change: read the place again so
      // the next click shows the list as it is now.
      onChanged?.();
    }
  };

  if (st.phase === "review" || st.phase === "working") {
    const { changes } = useList(v, st.mode);
    return (
      <div className={`space-y-1.5 rounded-2 border border-line-2 bg-bg-2 p-2 ${textSize}`} data-testid={`sandhold-${st.mode}-review`}>
        <p className="font-medium text-fg-1">{USE_HEADINGS[st.mode]}</p>
        <ul className="list-disc space-y-0.5 pl-4 text-fg-2">
          {changes.map((c) => (
            <li key={c.setting}>
              {changeLine(c)} <span className="font-mono text-fg-3">({c.setting})</span>
            </li>
          ))}
        </ul>
        {st.mode === "undo" && keptLines(v).length > 0 && <p className="text-fg-3">Left as they are: {keptLines(v).join("; ")}.</p>}
        {st.mode === "use" && acct?.needed && <SandholdAccountLines account={acct} heading={changes.length > 0} />}
        <p className="text-fg-3">{useFootnote(st.mode, acct)}</p>
        <div className="flex flex-wrap items-center gap-2">
          <Button size="sm" variant={st.mode === "use" ? "primary" : "danger-outline"} onClick={() => void apply(st.mode)} disabled={st.phase === "working"}>
            {st.phase === "working"
              ? "Changing"
              : st.mode === "use"
                ? canRegister(acct)
                  ? "Make these changes and connect"
                  : "Make these changes"
                : "Put these back"}
          </Button>
          <Button size="sm" variant="secondary" onClick={() => setSt({ phase: "idle", mode: st.mode })} disabled={st.phase === "working"}>
            Cancel
          </Button>
        </div>
      </div>
    );
  }

  return (
    <div className={`space-y-1.5 ${textSize}`}>
      {st.phase === "done" && (
        <p role="status" className="text-ok">
          {st.mode === "use" && st.connected ? USE_DONE_CONNECTED : USE_DONE[st.mode]}
        </p>
      )}
      {st.phase === "done" && st.message && <p className="text-fg-2">{st.message}</p>}
      {st.phase === "refused" && (
        <p role="alert" className="text-danger">
          {st.message}
          {st.fix ? ` ${st.fix}` : ""}
        </p>
      )}
      {v.note && st.phase === "done" && <p className="text-warn">{v.note}</p>}
      {st.phase === "done" && st.mode === "use" && !st.connected && next}
      {!v.in_use && v.refused && <p className="text-fg-3">{v.refused}</p>}
      {v.effective && <p className="text-fg-3">{v.effective}</p>}
      {offerUse(v) && (
        <div className="space-y-1">
          {!compact && (
            <p className="text-fg-2">
              Run sandboxed terminals on SandHold: one step turns it on here and makes New Terminal start on it. You see
              every setting it changes first, and can undo it.
            </p>
          )}
          <Button size="sm" variant="primary" onClick={() => setSt({ phase: "review", mode: "use" })} data-testid="sandhold-use">
            Use SandHold
          </Button>
        </div>
      )}
      {offerUndo(v) && (
        <button type="button" className="text-accent hover:underline" onClick={() => setSt({ phase: "review", mode: "undo" })} data-testid="sandhold-undo">
          Stop using SandHold
        </button>
      )}
    </div>
  );
}

/**
 * SandholdAccountLines is what the click does about an account: the node and
 * its offer in plain lines, and the Terms and DPA it accepts, as links.
 */
export function SandholdAccountLines({ account, heading = true }: { account: SandholdAccount; heading?: boolean }) {
  return (
    <div className="space-y-0.5" data-testid="sandhold-account">
      {heading && <p className="font-medium text-fg-1">And it connects this machine to SandHold:</p>}
      {accountText(account).map((l) => (
        <p key={l} className="text-fg-2">
          {l}
        </p>
      ))}
      {acceptsLegal(account) && (
        <p className="text-fg-2">
          Pressing it accepts SandHold&apos;s{" "}
          <a className="text-accent hover:underline" href={account.terms.url} target="_blank" rel="noreferrer noopener">
            Terms
          </a>{" "}
          and{" "}
          <a className="text-accent hover:underline" href={account.dpa.url} target="_blank" rel="noreferrer noopener">
            DPA
          </a>
          .
        </p>
      )}
    </div>
  );
}

/** SandholdUseFetched reads the place itself (the New Terminal dialog and
 *  the card before SandHold is turned on): nothing shows once SandHold is in
 *  use, except right after it was turned on here, when next (the node's
 *  Connect) follows. */
export function SandholdUseFetched({ onChanged, next }: { onChanged?: () => void; next?: ReactNode }) {
  const place = useApi<SandholdUsePlace>(BASE);
  const [usedHere, setUsedHere] = useState(false);
  if (!place.data?.use || (place.data.use.in_use && !usedHere)) return null;
  return (
    <SandholdUse
      place={place.data}
      compact
      initial={usedHere ? { phase: "done", mode: "use" } : undefined}
      next={next}
      onChanged={() => {
        setUsedHere(true);
        place.reload();
        onChanged?.();
      }}
    />
  );
}
