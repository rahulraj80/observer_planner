import { useState } from "react";
import { Button, Card, Input, JsonPreview, Pill, Select } from "@/components/primitives";
import { apiReason, fetchJSON } from "@/lib/api";
import { useApi } from "@/lib/useApi";
import { fmtUSD } from "@/lib/format";
import {
  BRIEFING_LEDGER_PATH,
  BRIEFING_OPPORTUNITIES_PATH,
  briefingAsk,
  briefingAskPast,
  briefingCoaching,
  briefingDiagnose,
  briefingSessionPath,
  briefingTriage,
  ledgerWords,
  type BriefingAnswer,
  type DiagnoseReply,
  type LedgerReply,
  type OpportunitiesReply,
  type TriageReply,
} from "@/lib/cliTwinsPlanner";

// BriefingToolsPanel - the Daily Briefing's question and analysis tools: the
// web twins of `observer briefing ask | ask-past | coaching | diagnose |
// triage | opportunities | session | ledger` (T23d). Every LLM surface calls
// a connection set up in Settings > LLM analysis; with none, the route answers
// no_connection and the panel says where to add one. Nothing here sends a
// transcript: the routes ground the model on the briefing's content-free
// evidence (or, for "ask about past sessions", your own session summaries).

const WINDOWS = [
  { value: "7d", label: "Last 7 days" },
  { value: "30d", label: "Last 30 days" },
  { value: "1y", label: "Last year" },
];

function noConnection(e: unknown): boolean {
  const s = apiReason(e).toLowerCase();
  return s.includes("no_connection") || s.includes("no llm") || s.includes("no connection");
}

function errWords(e: unknown): string {
  return noConnection(e)
    ? "No LLM connection is set up for this. Add one in Settings > LLM analysis."
    : apiReason(e);
}

function AnswerBox({ a }: { a: BriefingAnswer }) {
  return (
    <div className="space-y-1 rounded-3 border border-line-2 bg-bg-2 p-3 text-[12px]">
      <p className="whitespace-pre-wrap text-fg-1">{a.answer}</p>
      <p className="text-[11px] text-fg-3">
        {a.model ? `${a.model}${a.connection_name ? ` via ${a.connection_name}` : ""}` : "No model call (nothing to ground it on)."}
        {a.retrieved ? ` Grounded on ${a.retrieved} of your session summaries.` : ""}
        {a.patterns || a.rules ? ` Grounded on ${a.patterns ?? 0} failure patterns and ${a.rules ?? 0} recovery rules.` : ""}
      </p>
    </div>
  );
}

/** useRun is one button's state: busy, its result and its error. */
function useRun<T>() {
  const [busy, setBusy] = useState(false);
  const [out, setOut] = useState<T | null>(null);
  const [err, setErr] = useState("");
  async function run(f: () => Promise<T>) {
    setBusy(true);
    setErr("");
    try {
      setOut(await f());
    } catch (e) {
      setOut(null);
      setErr(errWords(e));
    } finally {
      setBusy(false);
    }
  }
  return { busy, out, err, run };
}

function ErrLine({ err }: { err: string }) {
  return err ? (
    <p role="alert" className="text-[12px] text-danger">
      {err}
    </p>
  ) : null;
}

export function BriefingToolsPanel({ date, sessionIds }: { date: string; sessionIds: string[] }) {
  const [question, setQuestion] = useState("");
  const [pastQuestion, setPastQuestion] = useState("");
  const [pastWindow, setPastWindow] = useState("1y");
  const [failWindow, setFailWindow] = useState("30d");
  const [sessionId, setSessionId] = useState("");
  const ask = useRun<BriefingAnswer>();
  const askPast = useRun<BriefingAnswer>();
  const coach = useRun<BriefingAnswer>();
  const diagnose = useRun<DiagnoseReply>();
  const triage = useRun<TriageReply>();
  const session = useRun<unknown>();
  const opps = useApi<OpportunitiesReply>(BRIEFING_OPPORTUNITIES_PATH, { date }, [date]);
  const ledger = useApi<LedgerReply>(BRIEFING_LEDGER_PATH, { limit: 20 }, []);

  const ordered = triage.out?.opportunities ?? opps.data?.opportunities ?? [];
  const sid = sessionId || sessionIds[0] || "";

  return (
    <section className="space-y-3" data-testid="briefing-tools">
      <h2 className="text-[12px] font-medium uppercase tracking-wide text-fg-3">Ask and analyze</h2>

      <Card id="briefing-ask" title="Ask about this day" sub="A question about this briefing's numbers, answered by your LLM connection from the briefing's evidence only.">
        <div className="space-y-2">
          <Input label="Question" value={question} onChange={(e) => setQuestion(e.target.value)} placeholder="Why did spend go up?" />
          <Button size="sm" variant="primary" loading={ask.busy} disabled={!question.trim()} onClick={() => void ask.run(() => briefingAsk(question.trim(), date))}>
            Ask
          </Button>
          {ask.out && <AnswerBox a={ask.out} />}
          <ErrLine err={ask.err} />
        </div>
      </Card>

      <Card id="briefing-ask-past" title="Ask about past sessions" sub="Searches your own session summaries (never transcripts) and answers from them.">
        <div className="space-y-2">
          <Input label="Question" value={pastQuestion} onChange={(e) => setPastQuestion(e.target.value)} placeholder="When did I last fix the flaky test?" />
          <Select label="Look back" value={pastWindow} onChange={(e) => setPastWindow(e.target.value)} options={WINDOWS} />
          <Button size="sm" variant="primary" loading={askPast.busy} disabled={!pastQuestion.trim()} onClick={() => void askPast.run(() => briefingAskPast(pastQuestion.trim(), pastWindow))}>
            Ask
          </Button>
          {askPast.out && <AnswerBox a={askPast.out} />}
          <ErrLine err={askPast.err} />
        </div>
      </Card>

      <Card id="briefing-coaching" title="Coaching and failure diagnosis" sub="Reads your recurring failures and how you recovered from them. Coaching writes a short note; Diagnose gives each pattern a likely cause and one next step.">
        <div className="space-y-2">
          <Select label="Window" value={failWindow} onChange={(e) => setFailWindow(e.target.value)} options={WINDOWS} />
          <div className="flex flex-wrap gap-2">
            <Button size="sm" variant="primary" loading={coach.busy} onClick={() => void coach.run(() => briefingCoaching(failWindow))}>
              Coaching note
            </Button>
            <Button size="sm" variant="secondary" loading={diagnose.busy} onClick={() => void diagnose.run(() => briefingDiagnose(failWindow))}>
              Diagnose failures
            </Button>
          </div>
          {coach.out && <AnswerBox a={coach.out} />}
          <ErrLine err={coach.err} />
          {diagnose.out && (
            <div className="space-y-2 text-[12px]">
              {diagnose.out.diagnoses.length === 0 ? (
                <p className="text-fg-2">No recurring failure patterns in the last {diagnose.out.window_days} days.</p>
              ) : (
                diagnose.out.diagnoses.map((d) => (
                  <div key={d.index} className="rounded-3 border border-line-2 bg-bg-2 p-3">
                    <p className="font-medium text-fg-1">
                      {d.category}
                      {d.tool ? ` (${d.tool})` : ""}: {d.occurrences} times in {d.sessions} sessions
                    </p>
                    <p className="text-fg-2">{d.diagnosis}</p>
                    <p className="text-fg-1">Next step: {d.next_step}</p>
                  </div>
                ))
              )}
            </div>
          )}
          <ErrLine err={diagnose.err} />
        </div>
      </Card>

      <Card
        id="briefing-triage"
        title="Opportunities in priority order"
        sub="The day's savings opportunities, largest first. Prioritize asks your LLM connection to reorder and group them; no card is dropped."
        actions={
          <Button size="sm" variant="secondary" loading={triage.busy} disabled={!date} onClick={() => void triage.run(() => briefingTriage(date, ""))}>
            Prioritize
          </Button>
        }
      >
        <div className="space-y-2 text-[12px]">
          {triage.out?.summary && <p className="text-fg-1">{triage.out.summary}</p>}
          {(triage.out?.groups ?? []).map((g) => (
            <p key={g.label} className="text-fg-2">
              <Pill>{g.label}</Pill> {g.keys.length} cards
            </p>
          ))}
          {ordered.length === 0 ? (
            <p className="text-fg-3">No opportunities for this day.</p>
          ) : (
            <ol className="list-decimal space-y-1 pl-5">
              {ordered.map((o) => (
                <li key={o.dedup_key} className="text-fg-1">
                  {o.title}
                  {o.savings_usd ? <span className="text-fg-3"> ({fmtUSD(o.savings_usd)})</span> : null}
                </li>
              ))}
            </ol>
          )}
          <ErrLine err={triage.err} />
        </div>
      </Card>

      <Card id="briefing-session" title="Session detail" sub="One of the day's top sessions, as the briefing links it.">
        <div className="space-y-2">
          {sessionIds.length > 0 ? (
            <Select label="Session" value={sid} onChange={(e) => setSessionId(e.target.value)} options={sessionIds} mono />
          ) : (
            <Input label="Session id" value={sessionId} onChange={(e) => setSessionId(e.target.value)} mono />
          )}
          <Button size="sm" variant="secondary" loading={session.busy} disabled={!sid} onClick={() => void session.run(() => fetchJSON<unknown>(briefingSessionPath(sid)))}>
            Show detail
          </Button>
          {session.out != null && <JsonPreview value={session.out} maxHeight={260} label="Session detail" />}
          <ErrLine err={session.err} />
        </div>
      </Card>

      <Card id="briefing-ledger" title="Changes the briefing made" sub="Every Apply, Revert, Snooze and Resume from the opportunity cards, newest first.">
        <div className="space-y-1 text-[12px]">
          {(ledger.data?.events ?? []).length === 0 ? (
            <p className="text-fg-3">No changes yet.</p>
          ) : (
            <ul className="space-y-1">
              {(ledger.data?.events ?? []).map((e, i) => (
                <li key={i} className="flex gap-2">
                  <span className="font-mono text-[11px] text-fg-3">{e.time ? new Date(e.time).toLocaleString() : ""}</span>
                  <span className="text-fg-1">{ledgerWords(e)}</span>
                </li>
              ))}
            </ul>
          )}
          {ledger.data && ledger.data.skipped > 0 && <p className="text-fg-3">{ledger.data.skipped} unreadable lines skipped.</p>}
        </div>
      </Card>
    </section>
  );
}
