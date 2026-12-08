import { useState } from "react";
import { Card, ConfirmButton, Input } from "@/components/primitives";
import { apiReason } from "@/lib/api";
import { fmtInt, fmtUSD } from "@/lib/format";
import { demoSeed, type DemoSeedReply } from "@/lib/cliTwinsPlanner";

// DemoSeedCard - Settings > Storage "Load demo data": the web twin of
// `observer demoseed` (T23d). It writes synthetic multi-user activity
// (projects, sessions, model turns, actions) into THIS database so the
// dashboard and the Daily Briefing have something to show. Running it again
// replaces only rows an earlier demo load wrote. The button asks twice and
// says what it does before it does it.

function clampInt(v: string, lo: number, hi: number, dflt: number): number {
  const n = Number.parseInt(v, 10);
  if (!Number.isFinite(n)) return dflt;
  return Math.min(hi, Math.max(lo, n));
}

export function DemoSeedCard() {
  const [days, setDays] = useState("5");
  const [future, setFuture] = useState("20");
  const [users, setUsers] = useState("30");
  const [busy, setBusy] = useState(false);
  const [out, setOut] = useState<DemoSeedReply | null>(null);
  const [err, setErr] = useState("");

  async function seed() {
    setBusy(true);
    setErr("");
    setOut(null);
    try {
      setOut(
        await demoSeed({
          days: clampInt(days, 1, 90, 5),
          future: clampInt(future, 0, 90, 20),
          users: clampInt(users, 1, 30, 30),
        }),
      );
    } catch (e) {
      setErr(apiReason(e));
    } finally {
      setBusy(false);
    }
  }

  return (
    <Card
      id="settings-demo-seed"
      title="Load demo data"
      sub="Fills this database with made-up activity from synthetic users, for a demo or to try the Daily Briefing. It is not your data, and it mixes with your real sessions until a new load replaces it."
    >
      <div className="space-y-2 text-[12px]">
        <div className="grid grid-cols-3 gap-2">
          <Input label="Past days" type="number" min={1} max={90} value={days} onChange={(e) => setDays(e.target.value)} />
          <Input label="Future days" type="number" min={0} max={90} value={future} onChange={(e) => setFuture(e.target.value)} />
          <Input label="Users" type="number" min={1} max={30} value={users} onChange={(e) => setUsers(e.target.value)} />
        </div>
        <ConfirmButton
          size="sm"
          variant="danger-outline"
          loading={busy}
          confirmLabel="Click again: load demo data"
          armedNote="Loads demo data into this database: synthetic projects, sessions and costs that show up beside your own."
          onConfirm={() => void seed()}
        >
          Load demo data
        </ConfirmButton>
        {out && (
          <p role="status" className="text-fg-1">
            Loaded {fmtInt(out.sessions)} sessions and {fmtInt(out.api_turns)} model turns for {fmtInt(out.users)} users over{" "}
            {fmtInt(out.days)} past and {fmtInt(out.future_days)} future days (about {fmtUSD(out.estimated_cost_usd)} of made-up spend).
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
