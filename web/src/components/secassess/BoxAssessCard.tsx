import { useEffect, useState } from "react";
import { Play } from "lucide-react";
import { Button, Card, Pill } from "@/components/primitives";
import { TitleWithHelp } from "@/components/HelpInd";
import { useApi } from "@/lib/useApi";
import type { SecurityProject } from "@/lib/codeSecurity";
import { ASSESS_LIST_PATH, assessPolling, type AssessList, type AssessRun } from "@/lib/secAssess";
import { isBoxKind } from "@/lib/secAssessBox";
import { AssessBoxPlan } from "./AssessBoxPlan";
import { AssessBoxRunDetail } from "./AssessBoxRunDetail";
import { AssessReportDialog } from "./AssessReportDialog";
import { fmtRelative } from "@/lib/format";

// BoxAssessCard is the Code security Overview's card for the box assessment (W2 of
// the sandbox build), beside the Security assessments card: one button that opens
// the plan, and the recent box runs with each step's status in closed words. It is
// Observer-run (no agent, no terminal; a model key only for the optional model review), so it has its own card rather
// than a row of the agent-shaped one. Hidden when the daemon has no such kind.

const POLL_MS = 15_000;
const LIVE_POLL_MS = 3_000;

export function BoxAssessCard({ projects }: { projects: SecurityProject[] }) {
  const [polling, setPolling] = useState(false);
  const [live, setLive] = useState(false);
  const list = useApi<AssessList>(ASSESS_LIST_PATH, undefined, [], { refreshMs: polling ? (live ? LIVE_POLL_MS : POLL_MS) : 0 });
  useEffect(() => setLive((list.data?.runs ?? []).some((r) => r.box?.live === true)), [list.data]);
  useEffect(() => setPolling(assessPolling(list.data)), [list.data]);
  const [planOpen, setPlanOpen] = useState(false);
  const [reportRun, setReportRun] = useState<AssessRun | null>(null);

  if (list.notInstalled || list.status === 404) return null;
  const data = list.data;
  const kind = data?.kinds.find(isBoxKind);
  if (data && !kind) return null;
  const runs = (data?.runs ?? []).filter((r) => r.box).slice(0, 5);
  const hasProject = projects.some((p) => !!p.root_path);

  return (
    <Card
      className="min-w-0"
      title={<TitleWithHelp text="Assess in a SandHold box" helpId="card.code_security_assess_box" />}
      sub="Copy a project, or a repository at one commit, into a SandHold sandbox box and scan it there, with no network and no agent. A model key is used only if you add the optional model review. A static scan that finds nothing says so as none reported, which is not a clearance."
      stale={list.isStale}
    >
      <div className="min-w-0 space-y-3 text-[12.5px]" data-testid="assess-box-card">
        <div className="flex flex-wrap items-center gap-2">
          <Button size="sm" variant="secondary" iconLeft={Play} disabled={!data || !hasProject} onClick={() => setPlanOpen(true)} data-testid="assess-box-start">
            Start
          </Button>
          {!hasProject && data && <span className="text-[11.5px] text-fg-3">No project with a folder on this machine is known yet.</span>}
        </div>
        {runs.length > 0 && (
          <ul className="m-0 list-none p-0" aria-label="Recent box assessments">
            {runs.map((r) => (
              <li key={r.id} className="space-y-1 border-b border-line-1 py-2 last:border-b-0" data-testid="assess-box-run">
                <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                  <span className="text-fg-2">{r.project_name || "Unknown project"}</span>
                  <span className="text-fg-3">{fmtRelative(r.created_at)}</span>
                  {r.box && (
                    <Pill variant="neutral" case="none">
                      {r.box.isolation || r.box.tier}
                    </Pill>
                  )}
                  {r.files.report && (
                    <Button size="sm" variant="ghost" onClick={() => setReportRun(r)}>
                      Report
                    </Button>
                  )}
                </div>
                {r.box && <AssessBoxRunDetail box={r.box} />}
              </li>
            ))}
          </ul>
        )}
      </div>
      {planOpen && <AssessBoxPlan projects={projects} runs={data?.runs} onClose={() => setPlanOpen(false)} />}
      {reportRun && <AssessReportDialog run={reportRun} onClose={() => setReportRun(null)} />}
    </Card>
  );
}
