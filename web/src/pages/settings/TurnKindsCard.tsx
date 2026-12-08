import { useState } from "react";
import { Button, Card, ConfirmButton } from "@/components/primitives";
import { apiReason } from "@/lib/api";
import { useApi } from "@/lib/useApi";
import { fmtInt, fmtPct } from "@/lib/format";
import { KINDS_STATS_PATH, kindsBackfill, type KindsBackfillReply, type KindsStatsReply } from "@/lib/cliTwinsPlanner";

// TurnKindsCard - Settings > Backfill "Turn kinds": the web twins of
// `observer kinds stats` and `observer kinds backfill` (T23d). Stats is the
// turn_kind distribution on api_turns; Preview is the verb's --dry-run; Fill
// classifies the turns that have no kind with the offline classifier. It
// only fills empty rows, so it is safe to run again.

export function TurnKindsCard() {
  const stats = useApi<KindsStatsReply>(KINDS_STATS_PATH);
  const [busy, setBusy] = useState(false);
  const [out, setOut] = useState<KindsBackfillReply | null>(null);
  const [err, setErr] = useState("");

  async function run(dryRun: boolean) {
    setBusy(true);
    setErr("");
    try {
      setOut(await kindsBackfill({ dry_run: dryRun }));
      if (!dryRun) stats.reload();
    } catch (e) {
      setErr(apiReason(e));
    } finally {
      setBusy(false);
    }
  }

  const s = stats.data;
  const empty = s?.by_kind.find((k) => k.kind === "NULL/empty")?.count ?? 0;
  return (
    <Card id="settings-turn-kinds" title="Turn kinds" sub="What kind of work each model turn was (chat, agentic, completion...). Turns the router did not classify can be filled in here.">
      <div className="space-y-2 text-[12px]">
        {s && s.total === 0 && <p className="text-fg-3">No model turns recorded yet.</p>}
        {s && s.total > 0 && (
          <ul className="space-y-0.5" data-testid="turn-kinds-stats">
            {s.by_kind.map((k) => (
              <li key={k.kind} className="flex justify-between gap-4">
                <span className="font-mono text-fg-1">{k.kind}</span>
                <span className="text-fg-2">
                  {fmtInt(k.count)} ({fmtPct(k.count / s.total)})
                </span>
              </li>
            ))}
          </ul>
        )}
        <div className="flex flex-wrap gap-2">
          <Button size="sm" variant="secondary" loading={busy} onClick={() => void run(true)}>
            Preview
          </Button>
          <ConfirmButton
            size="sm"
            variant="primary"
            loading={busy}
            disabled={s != null && empty === 0}
            confirmLabel="Click again to fill"
            armedNote="Writes a kind on every turn that has none. Turns that already have one are left as they are."
            onConfirm={() => void run(false)}
          >
            Fill missing kinds
          </ConfirmButton>
        </div>
        {out && (
          <p role="status" className="text-fg-1">
            {out.dry_run
              ? `Would classify ${fmtInt(out.updated)} of ${fmtInt(out.scanned)} turns without a kind.`
              : `Classified ${fmtInt(out.updated)} of ${fmtInt(out.scanned)} turns without a kind.`}
          </p>
        )}
        {err && (
          <p role="alert" className="text-danger">
            {err}
          </p>
        )}
      </div>
    </Card>
  );
}
