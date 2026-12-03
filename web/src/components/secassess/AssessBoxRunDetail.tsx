import { Pill } from "@/components/primitives";
import { boxFilesLine, boxGoneWords, boxRunLine, boxSourceLine, boxStatusLabel, boxStatusTone, boxStepFilesWords, type AssessBoxRun } from "@/lib/secAssessBox";

// AssessBoxRunDetail is a box assessment run's part of a row of the runs list: the
// plan's steps while the job goes, and once it ended each step with its status in
// closed words and the node's own word on the boxes. The model review row says it is
// model-generated, how many comments were kept (never counted as findings) and what the
// call cost, as it is (paid for a keyed model, free for a free one). A static scan that reported
// nothing says "None reported" (never "clean"); a step that ran the project's code
// says "Observed". Counts and words only: no path, no finding text, no command; a repository run names the address and commit it was asked for.

export function AssessBoxRunDetail({ box }: { box: AssessBoxRun }) {
  return (
    <div className="space-y-1" data-testid="assess-run-box">
      <div className="text-[11.5px] text-fg-2" data-testid="assess-run-box-line">
        {boxRunLine(box)}
      </div>
      <div className="break-all text-[11.5px] text-fg-3" data-testid="assess-run-box-source">
        {boxSourceLine(box)}
      </div>
      {box.live && (
        <div
          className="h-1.5 w-full max-w-xs overflow-hidden rounded-full bg-bg-3"
          role="progressbar"
          aria-label="Steps done"
          aria-valuemin={0}
          aria-valuemax={Math.max(box.planned.length, 1)}
          aria-valuenow={box.done}
        >
          <div className="h-full bg-accent" style={{ width: `${Math.round((100 * box.done) / Math.max(box.planned.length, 1))}%` }} />
        </div>
      )}
      {box.results.length > 0 && (
        <ul className="m-0 list-none space-y-0.5 p-0 text-[11.5px]" aria-label="Steps of the box assessment">
          {box.results.map((r) => (
            <li key={r.step} className="flex flex-wrap items-baseline gap-x-2" data-testid="assess-run-box-step">
              <span className="font-medium text-fg-1">{r.step}</span>
              <Pill variant={boxStatusTone(r.status)} case="none">
                {boxStatusLabel(r.status)}
              </Pill>
              {r.step === "review" && (
                <Pill variant="info" case="none">
                  Model-generated
                </Pill>
              )}
              <span className="min-w-0 break-words text-fg-2">{r.words}</span>
              {r.model && <span className="break-all text-fg-3">{r.model}</span>}
              {r.findings > 0 && <span className="text-fg-3">{`${r.findings} ${r.findings === 1 ? "finding" : "findings"}`}</span>}
              {r.engine && <span className="text-fg-3">{`${r.engine}${r.version ? ` ${r.version}` : ""}`}</span>}
              {boxStepFilesWords(r) && <span className="text-fg-3" data-testid="assess-run-box-files">{boxStepFilesWords(r)}</span>}
              {r.host_words && <span className="basis-full break-words text-fg-2" data-testid="assess-run-box-host">{r.host_words}</span>}
              {r.cost_words && <span className="basis-full break-words text-fg-3" data-testid="assess-run-box-cost">{r.cost_words}</span>}
            </li>
          ))}
        </ul>
      )}
      {box.stop_words && (
        <div className="text-[11.5px] text-warn" data-testid="assess-run-box-stop">
          {box.stop_words}
        </div>
      )}
      {!box.live && boxFilesLine(box) && (
        <div className="text-[11.5px] text-fg-3" data-testid="assess-run-box-filesline">{`${boxFilesLine(box)} ${boxGoneWords(box)}`}</div>
      )}
    </div>
  );
}
