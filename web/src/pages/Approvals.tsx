// Approvals (approvals plan docs/plans/approvals-inbox-plan-2026-12-15.md 4,
// as built for the 2026-12-15 demo): what Observer holds for the person to
// decide, the exceptions the person made, and History. A request an AI agent
// made that only a person may take (Connect to SandHold, a launch, a hosted
// sandbox consent) waits here; Approve runs it once, exactly as it was asked,
// and a span other than once also lets later ones of the same kind (and
// project) run without waiting, until the person removes the exception.
//
// Only a person decides. The daemon refuses a decision from a browser it
// attributes to an AI agent, and says so in the read (viewer.can_decide), so
// such a browser shows the requests, the reason, and "Open in my browser".
// Every action here is also `observer approvals ...` in a terminal.

import { useMemo, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { Check, ExternalLink, History, ShieldCheck, Terminal, X } from "lucide-react";
import { Button, Callout, Card, EmptyState, PageHeader, Pill, Select, Skeleton, TabStrip } from "@/components/primitives";
import { ApiError, apiReason, fetchJSON, localConfirmHeaders } from "@/lib/api";
import { useApi } from "@/lib/useApi";
import { navIcon } from "@/lib/nav";
import {
  ACTION_LABELS,
  AGENT_BROWSER_BANNER,
  approveCommand,
  approveLabel,
  matchesItem,
  resultLines,
  tabFrom,
  untilText,
  type ApprovalException,
  type ApprovalItem,
  type ApprovalRecord,
  type ApprovalsTab,
  type ApprovalsView,
  type ApproveAnswer,
  type SpanId,
} from "@/lib/approvals";

/** refusalText reads a refused decision's words. */
function refusalText(e: unknown): string {
  if (e instanceof ApiError) {
    try {
      const b = JSON.parse(e.body) as { error?: string; fix?: string };
      if (b.error) return b.fix ? `${b.error} ${b.fix}` : b.error;
    } catch {
      // Not JSON: the reason below.
    }
  }
  return apiReason(e);
}

async function post<T>(path: string, body: unknown): Promise<T> {
  return fetchJSON<T>(path, undefined, { method: "POST", headers: await localConfirmHeaders(), body: JSON.stringify(body) });
}

export function ApprovalsPage() {
  const [params, setParams] = useSearchParams();
  const tab = tabFrom(params.get("tab"));
  const wanted = params.get("item");
  const page = useApi<ApprovalsView>("/api/approvals", undefined, [], { refreshMs: 5_000 });
  const data = page.data;
  const [opened, setOpened] = useState("");

  const liveExceptions = useMemo(() => (data?.exceptions ?? []).filter((e) => e.active).length, [data?.exceptions]);
  const setTab = (t: ApprovalsTab) => {
    const next = new URLSearchParams(params);
    if (t === "waiting") next.delete("tab");
    else next.set("tab", t);
    setParams(next, { replace: true });
  };

  async function openInMyBrowser() {
    setOpened("");
    try {
      await post("/api/approvals/open-in-browser", wanted ? { id: wanted } : {});
      setOpened("Your default browser opened the Approvals page. Decide there.");
    } catch (e) {
      setOpened(refusalText(e));
    }
  }

  return (
    <div className="space-y-5 p-4 sm:p-6">
      <PageHeader
        title="Approvals"
        icon={navIcon("approvals")}
        sub="What Observer is holding for you to decide, and the exceptions you allowed. Only you decide: an AI agent can ask, never approve."
      />

      {data?.viewer.opened_by_agent && (
        <Callout
          tone="warn"
          title={AGENT_BROWSER_BANNER}
          action={
            data.viewer.can_open_browser ? (
              <Button variant="primary" onClick={() => void openInMyBrowser()}>
                <ExternalLink size={14} aria-hidden /> {ACTION_LABELS.open}
              </Button>
            ) : null
          }
        >
          <p>
            Observer traces this browser to an AI agent's process, so a click here could be the agent's. Decide from your own browser,
            or in your own terminal with <code className="font-mono">observer approvals</code> (or{" "}
            <code className="font-mono">observer approvals open</code> to open this page in your browser).
          </p>
          {opened && <p className="mt-1">{opened}</p>}
        </Callout>
      )}
      {data?.viewer.unverified && !data.viewer.opened_by_agent && (
        <p className="text-[12px] text-fg-3">Observer could not identify this browser's process, so it decides as an unverified browser; History records it so.</p>
      )}

      <TabStrip<ApprovalsTab>
        idPrefix="approvals"
        ariaLabel="Approvals"
        value={tab}
        onChange={setTab}
        tabs={[
          { id: "waiting", label: "Waiting", count: data?.waiting.length ?? null },
          { id: "exceptions", label: "Exceptions", count: liveExceptions || null },
          { id: "history", label: "History" },
        ]}
      />

      {page.error && !data && (
        <Callout tone="danger" title="The daemon did not answer">
          {apiReason(page.error)} Start it with <code className="font-mono">observer start</code>.
        </Callout>
      )}
      {!data && !page.error && <Skeleton className="h-32" />}

      {data && tab === "waiting" && <WaitingList view={data} wanted={wanted} onChanged={page.reload} />}
      {data && tab === "exceptions" && <ExceptionsList view={data} onChanged={page.reload} />}
      {data && tab === "history" && <HistoryList rows={data.history} />}
    </div>
  );
}

function WaitingList({ view, wanted, onChanged }: { view: ApprovalsView; wanted: string | null; onChanged: () => void }) {
  if (!view.holds_enabled) {
    return (
      <EmptyState
        title="This dashboard holds nothing"
        body="Requests an AI agent makes that only you may take are refused here, not held: this dashboard runs without the daemon's hold store."
        illustration="all-clear"
      />
    );
  }
  if (view.waiting.length === 0) {
    return (
      <EmptyState
        title="Nothing is waiting for you."
        body="When an AI agent asks for something only you may do (connect this machine to SandHold, start an agent, agree to what a sandbox sends), it waits here until you decide."
        illustration="all-clear"
      />
    );
  }
  return (
    <div className="space-y-3">
      {view.waiting.map((it) => (
        <WaitingRow key={it.id} item={it} canDecide={view.viewer.can_decide} reason={view.viewer.reason} highlight={matchesItem(it.id, wanted)} onChanged={onChanged} />
      ))}
    </div>
  );
}

function WaitingRow({
  item,
  canDecide,
  reason,
  highlight,
  onChanged,
}: {
  item: ApprovalItem;
  canDecide: boolean;
  reason?: string;
  highlight: boolean;
  onChanged: () => void;
}) {
  const [span, setSpan] = useState<SpanId>("once");
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [answer, setAnswer] = useState<ApproveAnswer | null>(null);
  const why = canDecide ? undefined : reason || "This browser may not decide.";

  async function decide(verb: "approve" | "reject" | "dismiss") {
    setBusy(verb);
    setError("");
    try {
      const a = await post<ApproveAnswer>(`/api/approvals/${encodeURIComponent(item.id)}/${verb}`, verb === "approve" ? { span } : {});
      if (verb === "approve") setAnswer(a);
      else onChanged();
    } catch (e) {
      setError(refusalText(e));
    } finally {
      setBusy("");
    }
  }

  if (answer) {
    const lines = resultLines(answer.result);
    return (
      <Card title={`${answer.state_label}: ${item.what}`} icon={Check} sub={`Request ${item.short}`}>
        <div className="space-y-2 p-3 text-[12px]">
          {lines.map((l, i) => (
            <p key={i}>
              <span className="text-fg-3">{l.label}: </span>
              {l.href ? (
                <a className="text-accent underline" href={l.href} target="_blank" rel="noreferrer noopener">
                  {l.href}
                </a>
              ) : (
                <span className="font-mono text-fg-1">{l.text}</span>
              )}
            </p>
          ))}
          {answer.exception && (
            <p className="text-fg-2">
              Exception {answer.exception.short}: {answer.exception.span_label}. Later requests like this run without waiting; remove it
              under Exceptions.
            </p>
          )}
          <Button
            variant="secondary"
            onClick={() => {
              setAnswer(null);
              onChanged();
            }}
          >
            Done
          </Button>
        </div>
      </Card>
    );
  }

  return (
    <div
      id={`approval-${item.id}`}
      className={`rounded-3 border bg-bg-1 p-3 text-[12px] ${highlight ? "border-accent ring-1 ring-accent" : "border-line-1"}`}
    >
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <p className="text-[13px] font-medium text-fg-1">
          {item.initiator === "agent" ? "An AI agent asked to: " : ""}
          {item.what}
        </p>
        <span className="font-mono text-fg-3">{item.short}</span>
      </div>
      <p className="mt-1 text-fg-3">
        <Pill variant="warn">Held action</Pill> {item.parent_session_id ? `Session ${item.parent_session_id}` : "An AI agent"}
        {item.project ? ` · ${item.project}` : ""} · waiting for you · expires {new Date(item.expires_at).toLocaleString()}
      </p>
      {item.details.length > 0 && (
        <dl className="mt-2 grid grid-cols-[max-content_1fr] gap-x-3 gap-y-0.5">
          {item.details.map((d, i) => (
            <div key={i} className="contents">
              <dt className="text-fg-3">{d.label}</dt>
              <dd className={`break-all font-mono ${d.warn ? "text-warn" : "text-fg-1"}`}>
                {d.value}
                {d.warn ? " (look twice)" : ""}
              </dd>
            </div>
          ))}
        </dl>
      )}
      <div className="mt-3 flex flex-wrap items-end gap-2">
        <Select
          label="Allow"
          value={span}
          onChange={(e) => setSpan(e.target.value as SpanId)}
          options={item.spans.map((s) => ({ value: s.id, label: s.label }))}
          className="w-64"
          disabled={!canDecide}
        />
        <Button variant="primary" aria-disabled={!canDecide} disabled={busy !== "" || !canDecide} onClick={() => void decide("approve")}>
          <Check size={14} aria-hidden /> {approveLabel(span)}
        </Button>
        <Button variant="danger-outline" disabled={busy !== "" || !canDecide} aria-disabled={!canDecide} onClick={() => void decide("reject")}>
          <X size={14} aria-hidden /> {ACTION_LABELS.reject}
        </Button>
        <Button variant="ghost" disabled={busy !== "" || !canDecide} aria-disabled={!canDecide} onClick={() => void decide("dismiss")}>
          {ACTION_LABELS.dismiss}
        </Button>
      </div>
      {item.spans_note && <p className="mt-1 text-fg-3">{item.spans_note}</p>}
      {why && <p className="mt-1 text-warn">{why}</p>}
      <p className="mt-2 flex items-center gap-1 text-fg-3">
        <Terminal size={12} aria-hidden /> In your own terminal: <code className="font-mono text-fg-2">{approveCommand(item, span)}</code>
      </p>
      {error && (
        <p className="mt-1 text-danger" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}

function ExceptionsList({ view, onChanged }: { view: ApprovalsView; onChanged: () => void }) {
  const [error, setError] = useState("");
  if (view.exceptions.length === 0) {
    return (
      <EmptyState
        title="No exceptions"
        body="Everything Observer holds waits for you. Approve a request for a while, for its project or always, and it is listed here until it ends or you remove it."
        illustration="all-clear"
      />
    );
  }
  async function remove(e: ApprovalException) {
    setError("");
    try {
      await post(`/api/approvals/exceptions/${encodeURIComponent(e.id)}/remove`, {});
      onChanged();
    } catch (err) {
      setError(refusalText(err));
    }
  }
  return (
    <Card title="Exceptions" icon={ShieldCheck} sub="What runs without waiting for you, and until when. Removing one makes the next such request wait again.">
      <div className="overflow-x-auto p-2">
        <table className="w-full text-[12px]">
          <thead className="text-left text-fg-3">
            <tr>
              <th className="p-1">What</th>
              <th className="p-1">Bound to</th>
              <th className="p-1">Project</th>
              <th className="p-1">How long</th>
              <th className="p-1">Used</th>
              <th className="p-1">Made by</th>
              <th className="p-1" />
            </tr>
          </thead>
          <tbody>
            {view.exceptions.map((e) => (
              <tr key={e.id} className={`border-t border-line-1 ${e.active ? "" : "text-fg-3"}`}>
                <td className="p-1">
                  {e.kind_label} <span className="font-mono text-fg-3">{e.short}</span>
                </td>
                <td className="break-all p-1 font-mono">{e.subject || "this machine"}</td>
                <td className="break-all p-1 font-mono">{e.project || "every project"}</td>
                <td className="p-1">
                  {e.span_label}
                  <br />
                  <span className="text-fg-3">{untilText(e)}</span>
                </td>
                <td className="p-1">{e.uses}</td>
                <td className="p-1">
                  {e.decided_by} ({e.via})
                </td>
                <td className="p-1 text-right">
                  {e.active && (
                    <Button
                      variant="danger-outline"
                      size="sm"
                      disabled={!view.viewer.can_decide}
                      aria-disabled={!view.viewer.can_decide}
                      onClick={() => void remove(e)}
                    >
                      {ACTION_LABELS.remove}
                    </Button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {!view.viewer.can_decide && <p className="p-1 text-[12px] text-warn">{view.viewer.reason}</p>}
        {error && (
          <p className="p-1 text-[12px] text-danger" role="alert">
            {error}
          </p>
        )}
      </div>
    </Card>
  );
}

function HistoryList({ rows }: { rows: ApprovalRecord[] }) {
  if (rows.length === 0) {
    return <EmptyState title="Nothing decided yet" body="Every request you approve, reject or dismiss, and every one an exception let through, is kept here for 90 days." illustration="inbox" />;
  }
  return (
    <Card title="History" icon={History} sub="Who decided, how, and when. Kept 90 days.">
      <div className="overflow-x-auto p-2">
        <table className="w-full text-[12px]">
          <thead className="text-left text-fg-3">
            <tr>
              <th className="p-1">When</th>
              <th className="p-1">Request</th>
              <th className="p-1">State</th>
              <th className="p-1">Decided by</th>
              <th className="p-1">Via</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((r) => (
              <tr key={r.id} className="border-t border-line-1">
                <td className="p-1 whitespace-nowrap">{new Date(r.closed_at ?? r.opened_at).toLocaleString()}</td>
                <td className="p-1">
                  {r.what} <span className="font-mono text-fg-3">{r.short}</span>
                  {r.project ? <span className="text-fg-3"> · {r.project}</span> : null}
                </td>
                <td className="p-1">{r.state_label}</td>
                <td className="p-1">{r.decided_by ?? ""}</td>
                <td className="p-1">{r.via ?? ""}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </Card>
  );
}
