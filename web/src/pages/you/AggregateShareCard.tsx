import { useState } from "react";
import { Button, Callout, Card, ConfirmButton, Input } from "@/components/primitives";
import { apiReason, fetchJSON } from "@/lib/api";
import { useApi } from "@/lib/useApi";
import { dollarsShown, fmtDateTime, fmtInt, fmtUSD } from "@/lib/format";
import { postTwin } from "@/lib/cliTwins";
import type { MeAggregateShare } from "@/lib/you";
import {
  AGGREGATE_DISABLE_PATH,
  AGGREGATE_ENABLE_PATH,
  AGGREGATE_PREVIEW_PATH,
  AGGREGATE_SUBMIT_PATH,
  aggregateSubmitWords,
  type AggregatePreview,
  type AggregateSubmitReply,
} from "@/lib/cliTwinsMisc";

// AggregateShareCard - You > Consents, community aggregate sharing: the web
// twin of `observer aggregate preview|enable|disable|submit` (T18.3); the
// status line reads GET /api/me/aggregate-share (`aggregate status`).
//
// Agreeing is the person's act: the card shows the exact payload and the
// full disclosure first, and the route refuses a request an AI agent made.
// The agree call carries the digest of the disclosure shown, so a changed
// disclosure must be read again.

const MONTH = /^\d{4}-\d{2}$/;

export function AggregateShareCard() {
  const status = useApi<MeAggregateShare>("/api/me/aggregate-share");
  const [month, setMonth] = useState("");
  const [preview, setPreview] = useState<AggregatePreview | null>(null);
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const [note, setNote] = useState("");

  const st = status.data;
  if (!st || st.available === false) return null;
  const consented = st.status === "valid";
  const monthArg = month.trim();
  const monthBad = monthArg !== "" && !MONTH.test(monthArg);

  async function run(key: string, fn: () => Promise<void>) {
    setBusy(key);
    setErr("");
    setNote("");
    try {
      await fn();
    } catch (e) {
      setErr(apiReason(e));
    } finally {
      setBusy("");
    }
  }

  const loadPreview = () =>
    run("preview", async () => {
      setPreview(await fetchJSON<AggregatePreview>(AGGREGATE_PREVIEW_PATH, monthArg ? { month: monthArg } : undefined));
    });

  const enable = () =>
    run("enable", async () => {
      if (!preview) return;
      await postTwin(AGGREGATE_ENABLE_PATH, { disclosure_hash: preview.disclosure_hash });
      setNote("Sharing is on. Your consent is recorded.");
      status.reload();
    });

  const disable = () =>
    run("disable", async () => {
      const out = await postTwin<{ note: string }>(AGGREGATE_DISABLE_PATH, {});
      setNote(out.note);
      status.reload();
    });

  const submit = (dryRun: boolean) =>
    run(dryRun ? "dry" : "send", async () => {
      const out = await postTwin<AggregateSubmitReply>(AGGREGATE_SUBMIT_PATH, { month: monthArg, dry_run: dryRun });
      setNote(aggregateSubmitWords(out));
      status.reload();
    });

  const money = (n: number) => (dollarsShown() ? `, ${fmtUSD(n)}` : "");

  return (
    <Card
      id="you-aggregate"
      title="Community aggregate sharing"
      sub="Off unless you turn it on. Once a month it can send coarsened cost totals per model family and tool, with no content and no machine id."
    >
      <div className="space-y-3 text-[12px]">
        <p className="text-fg-2">
          {consented
            ? `On. You agreed${st.consented_at ? ` ${fmtDateTime(st.consented_at)}` : ""}.`
            : st.enabled
              ? "Switched on but paused: something changed since you agreed. Read the disclosure and agree again to resume."
              : "Off. Nothing is sent."}
        </p>

        <div className="flex flex-wrap items-end gap-2">
          <div className="w-36">
            <Input
              label="Month (optional)"
              placeholder="YYYY-MM"
              value={month}
              onChange={(e) => setMonth(e.target.value)}
              error={monthBad ? "Use YYYY-MM" : undefined}
              mono
            />
          </div>
          <Button size="sm" variant="secondary" loading={busy === "preview"} disabled={monthBad} onClick={() => void loadPreview()}>
            Preview what would be sent
          </Button>
          {consented && (
            <>
              <Button size="sm" variant="secondary" loading={busy === "dry"} disabled={monthBad} onClick={() => void submit(true)}>
                Dry run
              </Button>
              <ConfirmButton
                size="sm"
                variant="primary"
                loading={busy === "send"}
                disabled={monthBad}
                confirmLabel="Click again to send"
                armedNote="Sends one finished month's totals to the collector."
                onConfirm={() => void submit(false)}
              >
                Send now
              </ConfirmButton>
            </>
          )}
          {(consented || st.enabled) && (
            <ConfirmButton
              size="sm"
              variant="ghost"
              loading={busy === "disable"}
              confirmLabel="Click again to stop"
              armedNote="Stops future sharing. Records already sent are anonymous and cannot be deleted one by one."
              onConfirm={() => void disable()}
            >
              Stop sharing
            </ConfirmButton>
          )}
        </div>
        <p className="text-[11px] text-fg-3">Leave the month empty for the last finished month.</p>

        {preview && (
          <div className="space-y-2 rounded-2 border border-line-1 px-3 py-2">
            <div className="text-fg-1">
              {preview.submission.month}: {fmtInt(preview.submission.cells.length)} rows, {fmtInt(preview.turns_accurate)} proxy-measured turns
              {money(preview.cost_usd_accurate)}, {fmtInt(preview.turns_estimated)} estimated turns{money(preview.cost_usd_estimated)}.
            </div>
            <div className="text-[11px] text-fg-3">
              Destination: <code className="break-all font-mono">{preview.endpoint}</code>. Preview sends nothing.
            </div>
            <details>
              <summary className="cursor-pointer text-[11px] text-fg-2">Exact JSON that would be sent</summary>
              <pre className="mt-1 max-h-64 overflow-auto whitespace-pre-wrap break-all rounded-2 bg-bg-3 p-2 font-mono text-[10.5px] text-fg-2">
                {JSON.stringify(preview.submission, null, 2)}
              </pre>
            </details>
            {!consented && (
              <>
                <pre className="max-h-72 overflow-auto whitespace-pre-wrap rounded-2 bg-bg-3 p-2 font-mono text-[10.5px] text-fg-1">
                  {preview.disclosure}
                </pre>
                <ConfirmButton
                  size="sm"
                  variant="primary"
                  loading={busy === "enable"}
                  confirmLabel="Click again to agree"
                  armedNote="Records your consent to the disclosure above and turns sharing on."
                  onConfirm={() => void enable()}
                >
                  I agree, turn on sharing
                </ConfirmButton>
              </>
            )}
          </div>
        )}
        {!preview && !consented && <p className="text-[11px] text-fg-3">To turn it on, preview first: you will see the payload and the full disclosure.</p>}

        {note && (
          <p role="status" className="text-fg-1">
            {note}
          </p>
        )}
        {err && (
          <Callout tone="danger" title="Could not complete">
            {err}
          </Callout>
        )}
        <p className="text-[11px] text-fg-3">
          The same on the command line: <code className="font-mono">observer aggregate preview|enable|disable|submit</code>.
        </p>
      </div>
    </Card>
  );
}
