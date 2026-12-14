// SandholdConnect.tsx is the SandHold card's Connect and Disconnect buttons
// (Rahul, 2026-11-28: connecting runs from the dashboard, not the command
// line). Connect asks the daemon to start the node's browser sign-in, the
// same one `observer sandbox connect` runs; the card shows the code, opens
// the node's approval page in a new tab, and asks every few seconds until the
// person approved, refused, or the code ran out. An enrolled member of the
// Observer org gets "Connect through your org" instead: one click, no
// approval page, no key kept. The key the node gives never reaches this
// page. The states and their words are lib/sandholdConnect.ts's table.
//
// Shown on the Terminals > Sandboxes card, in the "Ask the node" panel while
// nothing is connected, and in the New Terminal dialog beside a SandHold row
// that is not connected (SandholdConnectFetched reads the place itself).

import { replaceNote } from "@/lib/sandholdOpen";
import { useEffect, useRef, useState } from "react";
import { Button } from "@/components/primitives";
import { ApiError, fetchJSON } from "@/lib/api";
import { useApi } from "@/lib/useApi";
import { SandholdAccountLines } from "@/components/SandholdUse";
import { accountReq, canRegister, type SandholdAccount } from "@/lib/sandholdUse";
import {
  connectBody,
  flowFromError,
  flowRow,
  FLOW_POLL_MS,
  minutesLeft,
  nodeAddressProblem,
  type SandholdConnectPlace,
  type SandholdFlow,
} from "@/lib/sandholdConnect";

const BASE = "/api/terminal/sandbox/sandhold";

type Refusal = { error: string; fix?: string };

export function SandholdConnect({
  place,
  onChanged,
  compact = false,
  account,
}: {
  place: SandholdConnectPlace | null;
  /** Called once the connection changed (connected, or disconnected). */
  onChanged?: () => void;
  /** A smaller form (the advisor panel, the New Terminal dialog). */
  compact?: boolean;
  /** The account Connect makes (tests give it; else read while not connected). */
  account?: SandholdAccount | null;
}) {
  const [flow, setFlow] = useState<SandholdFlow | null>(place?.connect ?? null);
  const [busy, setBusy] = useState("");
  const [refusal, setRefusal] = useState<Refusal | null>(null);
  const [said, setSaid] = useState<string[]>([]);
  const [other, setOther] = useState(false);
  const [node, setNode] = useState("");
  const [now, setNow] = useState(() => Date.now());
  const onChangedRef = useRef(onChanged);
  onChangedRef.current = onChanged;

  // A page reloaded while a sign-in waits picks it up again.
  useEffect(() => {
    if (place?.connect && !flow) setFlow(place.connect);
  }, [place?.connect, flow]);

  const token = place?.confirm_token ?? "";
  const row = flowRow(flow?.state);
  const [acct, setAcct] = useState<SandholdAccount | null>(account ?? null);
  const notConnected = !!place && !place.connected;

  // Not connected: read what Connect would do about an account (the
  // one-step sign-up on the usual node: its offer and the Terms it
  // accepts), unless a test gave it.
  useEffect(() => {
    if (account !== undefined || !notConnected || !token) return;
    let stop = false;
    fetchJSON<SandholdAccount>(`${BASE}/account`, undefined, { headers: { "X-Observer-Confirm": token } })
      .then((a) => {
        if (!stop) setAcct(a);
      })
      .catch(() => {
        // Without it Connect uses the node's sign-in page.
      });
    return () => {
      stop = true;
    };
  }, [account, notConnected, token]);
  const oneStep = !other && canRegister(acct);

  // While the sign-in runs, ask where it stands.
  useEffect(() => {
    if (!row.running || !token) return;
    let stop = false;
    const tick = async () => {
      try {
        const v = await fetchJSON<SandholdFlow>(`${BASE}/connect`, undefined, {
          headers: { "X-Observer-Confirm": token },
        });
        if (stop) return;
        setFlow(v);
        setNow(Date.now());
        if (v.state === "connected") onChangedRef.current?.();
      } catch {
        // A missed poll is tried again on the next tick.
      }
    };
    const id = window.setInterval(() => void tick(), FLOW_POLL_MS);
    return () => {
      stop = true;
      window.clearInterval(id);
    };
  }, [row.running, token]);

  if (!place) return null;

  const post = async <T,>(path: string, body: string): Promise<T> =>
    fetchJSON<T>(path, undefined, {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Observer-Confirm": token },
      body,
    });

  const refused = (e: unknown) => {
    if (e instanceof ApiError) {
      const r = flowFromError(e.body);
      if (r.flow) setFlow(r.flow);
      setRefusal({ error: r.error, fix: r.fix });
    } else {
      setRefusal({ error: e instanceof Error ? e.message : String(e) });
    }
  };

  async function connect() {
    const problem = nodeAddressProblem(other ? node : "");
    if (problem) {
      setRefusal({ error: problem });
      return;
    }
    setBusy("connect");
    setRefusal(null);
    setSaid([]);
    if (oneStep) {
      // The one-step sign-up: no page to open, the daemon answers once
      // this machine is connected (or why not).
      try {
        const v = await post<SandholdFlow>(`${BASE}/connect`, JSON.stringify({ account: accountReq(acct) }));
        setFlow(v);
        if (v.state === "connected") {
          setSaid([v.message ?? "Connected."]);
          onChanged?.();
        }
      } catch (e) {
        if (e instanceof ApiError) {
          try {
            const b = JSON.parse(e.body) as { account?: SandholdAccount };
            if (b.account) setAcct(b.account);
          } catch {
            // Not JSON: the refusal's text is shown below.
          }
        }
        refused(e);
      } finally {
        setBusy("");
      }
      return;
    }
    // Opened now, inside the click, so the browser lets it open; it is sent
    // to the approval page once the node gave it, and closed otherwise.
    const tab = window.open("", "_blank");
    if (tab) tab.opener = null;
    try {
      const v = await post<SandholdFlow>(`${BASE}/connect`, connectBody(other ? node : ""));
      setFlow(v);
      setNow(Date.now());
      if (tab) {
        if (v.open_page && v.page) tab.location.href = v.page;
        else tab.close();
      }
      if (v.state === "connected") onChanged?.();
    } catch (e) {
      tab?.close();
      refused(e);
    } finally {
      setBusy("");
    }
  }

  async function connectOrg() {
    setBusy("org");
    setRefusal(null);
    setSaid([]);
    try {
      const r = await post<{ message?: string[] }>(`${BASE}/connect/org`, connectBody(other ? node : ""));
      setSaid(r.message ?? []);
      setFlow(null);
      onChanged?.();
    } catch (e) {
      refused(e);
    } finally {
      setBusy("");
    }
  }

  async function cancel() {
    setBusy("cancel");
    try {
      setFlow(await post<SandholdFlow>(`${BASE}/connect/cancel`, "{}"));
    } catch (e) {
      refused(e);
    } finally {
      setBusy("");
    }
  }

  async function disconnect() {
    setBusy("disconnect");
    setRefusal(null);
    try {
      const r = await post<{ message?: string[] }>(`${BASE}/disconnect`, "{}");
      setSaid(r.message ?? []);
      setFlow(null);
      onChanged?.();
    } catch (e) {
      refused(e);
    } finally {
      setBusy("");
    }
  }

  const textSize = compact ? "text-[11px]" : "text-[12px]";

  if (row.running && flow) {
    const mins = minutesLeft(flow.expires_at, now);
    return (
      <div className="space-y-2" data-connect-state={flow.state}>
        <p className="font-medium text-fg-1">{row.title}</p>
        {(flow.offer ?? []).map((l) => (
          <p key={l} className={`${textSize} text-fg-2`}>
            {l}
          </p>
        ))}
        {row.showCode && flow.user_code && (
          <>
            <p className={`${textSize} text-fg-2`}>
              The page must show this same code:{" "}
              <span className="font-mono text-[14px] font-semibold tracking-wider text-fg-1" data-testid="sandhold-code">
                {flow.user_code}
              </span>
            </p>
            {flow.page && (
              <p className={textSize}>
                <a className="break-all text-accent hover:underline" href={flow.page} target="_blank" rel="noreferrer noopener">
                  Open the approval page
                </a>
                {!flow.same_node && (
                  <span className="text-warn">
                    {" "}
                    (it is not under {flow.node}: open it only if it is your node)
                  </span>
                )}
              </p>
            )}
            <p className={`${textSize} text-fg-3`}>
              New to SandHold? Create your account there with an email, a password and a code from an authenticator app;
              this machine is connected in the same step.
              {mins > 0 && ` The code works for ${mins} more ${mins === 1 ? "minute" : "minutes"}.`}
            </p>
          </>
        )}
        <Button size="sm" variant="ghost" onClick={() => void cancel()} disabled={busy !== ""}>
          {busy === "cancel" ? "Stopping" : "Stop"}
        </Button>
      </div>
    );
  }

  const ended = flow && row.tone === "warn";
  const otherField = (
    <div className="space-y-1">
      <label className={`block ${textSize} text-fg-3`}>
        Node address
        <input
          type="url"
          className="mt-0.5 block w-full rounded-1 border border-line-2 bg-bg-0 px-2 py-1 font-mono text-[12px] text-fg-1"
          placeholder="https://"
          value={node}
          onChange={(e) => setNode(e.target.value)}
        />
      </label>
    </div>
  );

  return (
    <div className="space-y-2" data-connect-state={flow?.state ?? "idle"}>
      {ended && (
        <p className={`${textSize} text-warn`} role="alert">
          {flow?.message}
          {flow?.fix ? ` ${flow.fix}` : ""}
        </p>
      )}
      {refusal && (
        <p className={`${textSize} text-warn`} role="alert">
          {refusal.error}
          {refusal.fix ? `${/[.!?]$/.test(refusal.error) ? " " : ". "}${refusal.fix}` : ""}
        </p>
      )}
      {said.map((l) => (
        <p key={l} className={`${textSize} text-fg-2`}>
          {l}
        </p>
      ))}
      {(flow?.notes ?? []).map((l) => (
        <p key={l} className={`${textSize} text-fg-3`}>
          {l}
        </p>
      ))}
      {other && otherField}
      <div className="flex flex-wrap items-center gap-2">
        {place.org_connect && !place.connected && (
          <Button size="sm" variant="primary" onClick={() => void connectOrg()} disabled={busy !== ""}>
            {busy === "org" ? "Connecting" : "Connect through your org"}
          </Button>
        )}
        {(!place.connected || other) && (
          <Button
            size="sm"
            variant={place.org_connect && !place.connected ? "secondary" : "primary"}
            onClick={() => void connect()}
            disabled={busy !== ""}
          >
            {busy === "connect" ? "Connecting" : place.connected ? "Connect to this node" : "Connect"}
          </Button>
        )}
        {place.connected && place.via !== "env" && (
          <Button size="sm" variant="danger-outline" onClick={() => void disconnect()} disabled={busy !== ""}>
            {busy === "disconnect" ? "Disconnecting" : "Disconnect"}
          </Button>
        )}
        <button type="button" className={`${textSize} text-accent hover:underline`} onClick={() => setOther(!other)}>
          {other ? "Use the usual node" : place.connected ? "Connect another node" : "Another node"}
        </button>
      </div>
      {!place.connected && !other && acct?.needed && (acct.one_step || acct.problem) && (
        <div className={textSize}>
          <SandholdAccountLines account={acct} heading={false} />
        </div>
      )}
      {!place.connected && !compact && !oneStep && (
        <p className={`${textSize} text-fg-3`}>
          {place.org_connect
            ? `Through your org: no sign-in page and no key kept; each call carries a short-lived token from your org, to ${place.org_node || "your org's node"}. `
            : ""}
          Connect opens SandHold{place.default_node && !other ? ` (${place.default_node})` : ""} in a new tab: create your
          account with an email, a password and a code from an authenticator app, or sign in, and this machine is connected
          in the same step. Observer keeps the key the node
          gives and sends it only to that node.
        </p>
      )}
      {place.connected && other && (
        <p className={`${textSize} text-fg-3`}>{replaceNote(place.via)}</p>
      )}
    </div>
  );
}

/** SandholdConnectFetched reads the place itself (the New Terminal dialog). */
export function SandholdConnectFetched({ onChanged }: { onChanged?: () => void }) {
  const place = useApi<SandholdConnectPlace>(BASE);
  if (!place.data || place.data.connected) return null;
  return (
    <SandholdConnect
      place={place.data}
      compact
      onChanged={() => {
        place.reload();
        onChanged?.();
      }}
    />
  );
}
