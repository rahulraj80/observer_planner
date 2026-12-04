import { useEffect, useId, useMemo, useRef, useState } from "react";
import { Play } from "lucide-react";
import { Button, Callout, Input, Modal, Select, Skeleton } from "@/components/primitives";
import { TitleWithHelp } from "@/components/HelpInd";
import { GatedLink } from "@/components/GatedLink";
import { apiCache, useApi } from "@/lib/useApi";
import { apiReason, fetchJSON, localConfirmHeaders } from "@/lib/api";
import { projectLabel, type SecurityProject } from "@/lib/codeSecurity";
import { ASSESS_LAUNCH_PATH, ASSESS_LIST_PATH, ASSESS_PLAN_PATH, assessDefaultProject, assessRefusalWords, type AssessPlan, type AssessRun } from "@/lib/secAssess";
import {
  BOX_FORM_EMPTY,
  BOX_HELD_WORDS,
  BOX_PROFILES_PATH,
  boxBytes,
  boxExtraHostsWords,
  boxHeld,
  boxFetchWords,
  boxLaunchBody,
  boxMiB,
  boxMissingProfiles,
  boxPlanPath,
  boxProfileOfferWords,
  boxReviewChoices,
  boxReviewKeyWords,
  boxReviewModelParam,
  boxReviewProfileOffer,
  boxReviewProvider,
  boxReviewWaiting,
  boxReviews,
  boxRunReachWords,
  boxRunsCode,
  boxStepNotInBox,
  type BoxForm,
  type BoxPlan,
  type BoxProfileOffer,
} from "@/lib/secAssessBox";
import { SubHeading } from "./modelParts";

// AssessBoxPlan is the plan of the box assessment (W2 of the sandbox build): the
// project, the steps with what each needs, the isolation, what will be copied, the
// minutes it may use, the two ticks that run the project's own code, and the
// measures in plain words. It decides nothing: GET .../plan runs the server's rules
// B1 to B13 and this dialog shows the answer. The files come from the project's
// folder, or from a repository at one pinned commit that a separate box fetches. The launch is confirmed by the upload
// scope key the plan showed, so a plan that went stale is refused, not run.
//
// The kind is Observer-run: no agent, no terminal. A model key is used only when the
// person adds the model review step (W3): that step runs in its own box with the key
// bound to the provider's host (the box sees a placeholder), sends a bounded
// selection of the files to that provider only on a tick, and is labelled as a
// model's opinion. Each open reads its own plan (the plan mints the run id), and a
// read is made after typing pauses.

const READ_DELAY_MS = 350;

// readKey and initialForm are seams for the component tests: a fixed read key makes the
// plan's address known, and an initial form opens the dialog on a given choice.
export function AssessBoxPlan({
  projects,
  runs,
  onClose,
  readKey,
  initialForm = BOX_FORM_EMPTY,
}: {
  projects: SecurityProject[];
  runs?: AssessRun[];
  onClose: () => void;
  readKey?: string;
  initialForm?: BoxForm;
}) {
  const options = useMemo(() => projects.filter((p) => !!p.root_path), [projects]);
  const [startHash] = useState(() => assessDefaultProject(options, runs)?.project_root_hash);
  const [picked, setPicked] = useState<string | null>(null);
  const project = options.find((p) => p.project_root_hash === picked) ?? options.find((p) => p.project_root_hash === startHash) ?? assessDefaultProject(options, undefined);

  const [form, setForm] = useState<BoxForm>(initialForm);
  const [applied, setApplied] = useState<BoxForm>(initialForm);
  const [starting, setStarting] = useState(false);
  const [startErr, setStartErr] = useState("");
  const [held, setHeld] = useState(false);
  const [offering, setOffering] = useState(false);
  const [offerWords, setOfferWords] = useState("");
  const nonce = useRef(readKey ?? Math.random().toString(36).slice(2, 10));

  useEffect(() => {
    const t = setTimeout(() => setApplied(form), READ_DELAY_MS);
    return () => clearTimeout(t);
  }, [form]);

  const path = project ? boxPlanPath(ASSESS_PLAN_PATH, project.project_root_hash, applied, nonce.current) : null;
  const read = useApi<AssessPlan>(path);
  const plan = read.data ?? null;
  const box = plan?.box;
  const reading = read.loading || read.isStale || read.isRefreshing || form !== applied;

  const runsCode = boxRunsCode(form.steps);
  const whyId = useId();
  let waiting: string | null = null;
  if (!project) waiting = "No project with a folder on this machine is known yet.";
  else if (!plan || !box) waiting = "Reading the plan";
  else if (!box.available) waiting = plan.reason ?? "This dashboard cannot run a box assessment.";
  else if (reading) waiting = "Reading the plan";
  else if (boxReviews(form) && boxReviewWaiting(box, form) && !boxReviewModelParam(form)) waiting = boxReviewWaiting(box, form);
  else if (!plan.ok) waiting = plan.reason || "The plan cannot start here.";
  else if (form.source === "repo" && (!form.repoUrl.trim() || !form.commit.trim())) waiting = "Type the repository address and the full commit.";
  else if (runsCode && !form.runConfirm) waiting = "Tick that you understand the project's code will run in a box.";
  else if (form.steps.includes("dast") && !form.dastAccept) waiting = "Tick that you accept an active scan of the app inside the box.";
  else if (boxReviewWaiting(box, form)) waiting = boxReviewWaiting(box, form);
  const canStart = waiting === null && !starting && !held;

  async function start() {
    if (!plan || !box?.scope_key || !project) return;
    setStarting(true);
    setStartErr("");
    try {
      const answer = await fetchJSON<unknown>(ASSESS_LAUNCH_PATH, undefined, {
        method: "POST",
        headers: await localConfirmHeaders(),
        body: JSON.stringify(boxLaunchBody(project.project_root_hash, plan.run_id, applied, box.scope_key)),
      });
      if (boxHeld(answer)) {
        setHeld(true);
        return;
      }
      apiCache.invalidate(ASSESS_LIST_PATH);
      onClose();
    } catch (e) {
      setStartErr(assessRefusalWords(e) ?? apiReason(e));
    } finally {
      setStarting(false);
    }
  }

  async function offerReviewProfile(provider: string) {
    setOffering(true);
    setOfferWords("");
    try {
      const out = await fetchJSON<{ profiles: BoxProfileOffer[] }>(BOX_PROFILES_PATH, undefined, {
        method: "POST",
        headers: await localConfirmHeaders(),
        body: JSON.stringify({ review: provider }),
      });
      setOfferWords(boxProfileOfferWords(out.profiles));
      read.reload();
    } catch (e) {
      setOfferWords(apiReason(e));
    } finally {
      setOffering(false);
    }
  }

  async function offerProfiles() {
    setOffering(true);
    setOfferWords("");
    try {
      const out = await fetchJSON<{ profiles: BoxProfileOffer[] }>(BOX_PROFILES_PATH, undefined, {
        method: "POST",
        headers: await localConfirmHeaders(),
        body: JSON.stringify({}),
      });
      setOfferWords(boxProfileOfferWords(out.profiles));
      read.reload();
    } catch (e) {
      setOfferWords(apiReason(e));
    } finally {
      setOffering(false);
    }
  }

  function set<K extends keyof BoxForm>(k: K, v: BoxForm[K]) {
    setForm((f) => ({ ...f, [k]: v }));
    setStartErr("");
    setHeld(false);
  }
  function toggleStep(id: string, on: boolean) {
    setForm((f) => ({ ...f, steps: on ? [...f.steps.filter((s) => s !== id), id] : f.steps.filter((s) => s !== id) }));
    setStartErr("");
    setHeld(false);
  }

  return (
    <Modal
      open
      onClose={onClose}
      title={<TitleWithHelp text="Assess in a SandHold box" helpId="card.code_security_assess_box" />}
      subtitle={project ? `In ${projectLabel(project)}` : undefined}
      width={720}
      bodyClassName="px-5 py-4"
      footer={
        <div className="flex flex-wrap items-center justify-end gap-2">
          {(startErr || held || waiting) && (
            <div id={whyId} className="m-0 min-w-0 flex-1 basis-48 space-y-0.5 text-left text-[11.5px]" data-testid="assess-box-reason">
              {startErr ? (
                <p role="alert" className="m-0 text-danger" data-testid="assess-box-start-error">
                  {startErr}
                </p>
              ) : held ? (
                <p className="m-0 text-fg-2" data-testid="assess-box-held">
                  {BOX_HELD_WORDS}{" "}
                  <GatedLink to="/terminals" className="text-accent hover:underline">
                    Open the Terminals page
                  </GatedLink>
                </p>
              ) : (
                <p className="m-0 text-fg-3">{waiting}</p>
              )}
            </div>
          )}
          <Button variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button variant="primary" iconLeft={Play} loading={starting} disabled={!canStart} aria-describedby={waiting || held ? whyId : undefined} onClick={() => void start()}>
            {held ? "Waiting for your confirmation" : "Start the run"}
          </Button>
        </div>
      }
    >
      <div className="space-y-4 text-[12.5px]" data-testid="assess-box-plan">
        <p className="m-0 text-fg-1">
          Observer copies the files into a SandHold sandbox box with no network, scans them there, reads the results back and deletes the boxes. It starts no agent
          {boxReviews(form) ? ", and uses a model key only for the model review below." : " and uses no model key."}
        </p>

        {options.length === 0 ? (
          <p className="m-0 text-fg-2" data-testid="assess-no-project">
            No project with a folder on this machine is known yet. Work in a project with an agent first, then come back.
          </p>
        ) : (
          <Select label="Project" value={project?.project_root_hash ?? ""} onChange={(e) => setPicked(e.target.value)} data-testid="assess-project">
            {options.map((p) => (
              <option key={p.project_root_hash} value={p.project_root_hash}>
                {projectLabel(p)}
              </option>
            ))}
          </Select>
        )}

        {read.loading && !plan && (
          <div className="space-y-2" role="status" aria-label="Reading the plan">
            <p className="m-0 text-fg-3">Reading the plan</p>
            <Skeleton className="h-10 w-full" />
          </div>
        )}
        {read.error && !plan && (
          <div className="space-y-2">
            <p role="alert" className="m-0 text-danger">{`The plan could not be read: ${apiReason(read.error)}`}</p>
            <Button size="sm" variant="secondary" onClick={read.reload}>
              Retry
            </Button>
          </div>
        )}
        {box && !box.available && (
          <Callout tone="warn" title="This dashboard cannot run a box assessment">
            {plan?.reason}
          </Callout>
        )}
        {box && box.available && !box.connected && (
          <Callout tone="info" title="Not connected to a SandHold node">
            Connect first: Terminals, Sandboxes, Use SandHold, or run observer sandbox connect.
          </Callout>
        )}

        {box && box.available && box.connected && (
          <>
            <section className="space-y-1.5" aria-labelledby="box-source" data-testid="assess-box-source">
              <h3 id="box-source" className="m-0 text-[12px] font-medium text-fg-2">
                Files
              </h3>
              <label className="flex cursor-pointer items-start gap-2 text-fg-1">
                <input type="radio" name="box-source" className="mt-0.5" checked={form.source === "folder"} onChange={() => set("source", "folder")} data-testid="assess-box-source-folder" />
                <span>The project&apos;s folder on this machine</span>
              </label>
              <label className={`flex items-start gap-2 text-fg-1 ${box.remote_clone_allowed ? "cursor-pointer" : "cursor-not-allowed opacity-70"}`}>
                <input type="radio" name="box-source" className="mt-0.5" checked={form.source === "repo"} disabled={!box.remote_clone_allowed} onChange={() => set("source", "repo")} data-testid="assess-box-source-repo" />
                <span>A repository at one commit</span>
              </label>
              {!box.remote_clone_allowed && (
                <p className="m-0 pl-6 text-[11.5px] text-fg-3" data-testid="assess-box-repo-off">
                  Cloning a repository into a box is off. Turn on Allow remote clone and list the git host under Terminals, Settings, Sandbox isolation to use it.
                </p>
              )}
              {form.source === "repo" && (
                <div className="space-y-2 pl-6">
                  <div className="grid gap-2 sm:grid-cols-2">
                    <Input label="Repository address" mono value={form.repoUrl} placeholder="https://github.com/owner/repo" autoComplete="off" spellCheck={false} onChange={(e) => set("repoUrl", e.target.value)} data-testid="assess-box-repo-url" />
                    <Input label="Full commit (40 characters)" mono value={form.commit} placeholder="0123456789abcdef0123456789abcdef01234567" autoComplete="off" spellCheck={false} onChange={(e) => set("commit", e.target.value)} data-testid="assess-box-commit" />
                  </div>
                  <p className="m-0 text-[11.5px] text-fg-3" data-testid="assess-box-fetch-words">
                    {boxFetchWords(box)}
                  </p>
                </div>
              )}
            </section>

            <section className="space-y-1.5" aria-labelledby="box-steps" data-testid="assess-box-steps">
              <h3 id="box-steps" className="m-0 text-[12px] font-medium text-fg-2">
                Steps
              </h3>
              {box.steps.map((s) => (
                <div key={s.id} className="space-y-0.5">
                  <label className="flex cursor-pointer items-start gap-2 text-fg-1">
                    <input type="checkbox" className="mt-0.5" checked={form.steps.includes(s.id)} disabled={boxStepNotInBox(s)} onChange={(e) => toggleStep(s.id, e.target.checked)} data-testid={`assess-box-step-${s.id}`} />
                    <span>
                      <span className="font-medium">{s.title}</span>
                      <span className="text-fg-3">{` — ${s.words}`}</span>
                    </span>
                  </label>
                  {(boxStepNotInBox(s) || (s.selected && !s.runs)) && s.skip_why && (
                    <p className="m-0 pl-6 text-[11.5px] text-warn" data-testid={`assess-box-skip-${s.id}`}>
                      {s.skip_why}
                    </p>
                  )}
                </div>
              ))}
            </section>

            {form.steps.includes("tests") && (
              <Input
                label="Test command"
                mono
                value={form.testCommand}
                placeholder="npm ci && npm test"
                help="One line, run in the run box from the project's folder. What it prints is kept as evidence of what it printed, not as a result."
                autoComplete="off"
                spellCheck={false}
                onChange={(e) => set("testCommand", e.target.value)}
                data-testid="assess-box-test-command"
              />
            )}
            {form.steps.includes("dast") && (
              <div className="grid gap-2 sm:grid-cols-2">
                <Input label="Command that starts the app" mono value={form.appStart} placeholder="python3 app.py" autoComplete="off" spellCheck={false} onChange={(e) => set("appStart", e.target.value)} data-testid="assess-box-app-start" />
                <Input label="Port it listens on" mono value={form.appPort} placeholder="8000" inputMode="numeric" autoComplete="off" onChange={(e) => set("appPort", e.target.value)} data-testid="assess-box-app-port" />
                <Input label="Path to start from (optional)" mono value={form.appPath} placeholder="/" autoComplete="off" spellCheck={false} onChange={(e) => set("appPath", e.target.value)} data-testid="assess-box-app-path" />
              </div>
            )}

            {box && boxReviews(form) && <ReviewSection box={box} form={form} set={set} offering={offering} onOffer={(id) => void offerReviewProfile(id)} offerWords={offerWords} />}

            <section className="space-y-1.5" data-testid="assess-box-isolation">
              <SubHeading>Isolation</SubHeading>
              <label className="flex cursor-pointer items-start gap-2 text-fg-1">
                <input type="checkbox" className="mt-0.5" checked={form.sealed} disabled={!box.sealed_offered} onChange={(e) => set("sealed", e.target.checked)} data-testid="assess-box-sealed" />
                <span>
                  {"Ask for Sealed instead of Vault. "}
                  <span className="text-fg-3">{box.sealed_offered ? "Sealed runs the box in its own userspace kernel; the default is Vault, a hardware virtual machine." : "This node does not offer Sealed."}</span>
                </span>
              </label>
              <p className="m-0 text-fg-3">{`The boxes will be asked for ${form.sealed ? "Sealed" : "Vault"}. A box the node gives less than that is deleted and the run does not start.`}</p>
            </section>

            <section className="space-y-1.5" data-testid="assess-box-extra-hosts">
              <SubHeading>Extra hosts</SubHeading>
              {boxExtraHostsWords(box) && (
                <p className="m-0 text-fg-1" data-testid="assess-box-extra-hosts-words">
                  {boxExtraHostsWords(box)}
                </p>
              )}
              <label className={`flex items-start gap-2 text-fg-1 ${box.extra_hosts?.off_by_setting ? "cursor-not-allowed opacity-70" : "cursor-pointer"}`}>
                <input
                  type="checkbox"
                  className="mt-0.5"
                  checked={!form.noExtraHosts && !box.extra_hosts?.off_by_setting}
                  disabled={!!box.extra_hosts?.off_by_setting}
                  onChange={(e) => set("noExtraHosts", !e.target.checked)}
                  data-testid="assess-box-extra-hosts-on"
                />
                <span>
                  {"Let the boxes reach the extra hosts where they apply. "}
                  <span className="text-fg-3">
                    proxy.golang.org and sum.golang.org for a Go project&apos;s tests, gitlab.com or bitbucket.org to fetch a repository from there. Untick to give every box only its strict list for this run; a step that needs one of them then says so and does not run.
                  </span>
                </span>
              </label>
              {box.extra_hosts?.off_by_setting && (
                <p className="m-0 text-[11.5px] text-fg-3" data-testid="assess-box-extra-hosts-setting">
                  Switched off for every run in Settings, Code security, Extra hosts for box assessments.
                </p>
              )}
              {(box.extra_hosts?.missing?.length ?? 0) > 0 && box.can_offer_profiles && boxMissingProfiles(box, form).length === 0 && (
                <Button size="sm" variant="secondary" loading={offering} onClick={() => void offerProfiles()} data-testid="assess-box-offer-hosts">
                  Add the extra hosts to the profiles
                </Button>
              )}
              {offerWords && boxMissingProfiles(box, form).length === 0 && (
                <p className="m-0 text-fg-2" data-testid="assess-box-offer-hosts-words">
                  {offerWords}
                </p>
              )}
            </section>

            {boxMissingProfiles(box, form).length > 0 && (
              <section className="space-y-1.5" data-testid="assess-box-profiles">
                <SubHeading>Profiles on the node</SubHeading>
                {boxMissingProfiles(box, form).map((p) => (
                  <p key={p.name} className="m-0 text-fg-2">{`${p.name}: ${p.words}`}</p>
                ))}
                {box.can_offer_profiles && (
                  <Button size="sm" variant="secondary" loading={offering} onClick={() => void offerProfiles()} data-testid="assess-box-offer">
                    Create the missing profiles
                  </Button>
                )}
                {offerWords && (
                  <p className="m-0 text-fg-2" data-testid="assess-box-offer-words">
                    {offerWords}
                  </p>
                )}
              </section>
            )}

            <section className="space-y-1" data-testid="assess-box-copied">
              <SubHeading>What will be copied</SubHeading>
              {form.source === "repo" ? (
                <p className="m-0 text-fg-2">The repository&apos;s files, without its .git folder, links and credential-shaped files.</p>
              ) : box.upload.refused ? (
                <p className="m-0 text-warn">{box.upload.refused}</p>
              ) : (
                <p className="m-0 text-fg-2">{`${box.upload.files} files, ${boxBytes(box.upload.bytes)}; ${box.upload.excluded} kept out (the .git folder, credential-shaped files, links).`}</p>
              )}
              {box.plan_memory_mib ? <p className="m-0 text-fg-3">{`Your plan allows ${boxMiB(box.plan_memory_mib)} of memory a box.`}</p> : null}
              <p className="m-0 text-fg-3">{`At most ${box.minutes} box minutes; today ${box.used_minutes} of ${box.daily_minutes} are used.`}</p>
            </section>

            {runsCode && (
              <section className="space-y-2" data-testid="assess-box-code-ticks">
                <label className="flex min-w-0 cursor-pointer items-start gap-2 rounded-2 border border-warn/40 bg-warn/10 px-2.5 py-2">
                  <input type="checkbox" className="mt-0.5" checked={form.runConfirm} onChange={(e) => set("runConfirm", e.target.checked)} data-testid="assess-box-run-confirm" />
                  <span className="min-w-0 text-fg-1">
                    The project&apos;s own code will run in a second box that reaches only the hosts named below. I understand that code which runs can print anything, so what it says is evidence and not a result.
                  </span>
                </label>
                <p className="m-0 text-[11.5px] text-fg-3" data-testid="assess-box-run-reach">
                  {boxRunReachWords(box)}
                </p>
                {form.steps.includes("dast") && (
                  <label className="flex min-w-0 cursor-pointer items-start gap-2 rounded-2 border border-warn/40 bg-warn/10 px-2.5 py-2">
                    <input type="checkbox" className="mt-0.5" checked={form.dastAccept} onChange={(e) => set("dastAccept", e.target.checked)} data-testid="assess-box-dast-accept" />
                    <span className="min-w-0 text-fg-1">I accept an active scan of the app inside that box. It never leaves the box.</span>
                  </label>
                )}
              </section>
            )}

            <section className="space-y-1" data-testid="assess-box-measures">
              <SubHeading>What this measures and what it does not</SubHeading>
              <ul className="m-0 list-disc space-y-0.5 pl-5 text-fg-2">
                {box.measures.map((m) => (
                  <li key={m}>{m}</li>
                ))}
              </ul>
            </section>
          </>
        )}
      </div>
    </Modal>
  );
}

// ReviewSection is the model review's part of the plan: the provider and model, where
// the key stands, what is sent and what it costs, and the tick that the selected
// files go to the provider. The key's value is never shown or typed here: it lives
// in a SandHold secret bound to the provider's host, and the review box sees only a
// placeholder for it.
function ReviewSection({
  box,
  form,
  set,
  offering,
  onOffer,
  offerWords,
}: {
  box: BoxPlan;
  form: BoxForm;
  set: <K extends keyof BoxForm>(k: K, v: BoxForm[K]) => void;
  offering: boolean;
  onOffer: (provider: string) => void;
  offerWords: string;
}) {
  const listId = useId();
  const picked = boxReviewProvider(box, form);
  const offer = boxReviewProfileOffer(box, form);
  const choices = boxReviewChoices(box);
  return (
    <section className="space-y-2 rounded-2 border border-line-1 px-3 py-2.5" data-testid="assess-box-review">
      <SubHeading>Model review</SubHeading>
      <p className="m-0 text-fg-2" data-testid="assess-box-review-words">
        A model you choose reads a bounded selection of the files in a separate Vault box and writes a review. The review is the model&apos;s opinion: it is labelled that way in the report, kept apart from the scanners&apos; findings, and it closes nothing.
      </p>
      <div className="grid gap-2 sm:grid-cols-2">
        <Select label="Provider" value={form.reviewProvider} onChange={(e) => set("reviewProvider", e.target.value)} data-testid="assess-box-review-provider">
          <option value="">Pick a provider</option>
          {choices.map((p) => (
            <option key={p.id} value={p.id}>
              {p.title}
            </option>
          ))}
        </Select>
        <Input
          label="Model"
          mono
          list={listId}
          value={form.reviewModel}
          placeholder={picked?.models[0]?.id ?? "the provider's model id"}
          autoComplete="off"
          spellCheck={false}
          onChange={(e) => set("reviewModel", e.target.value)}
          data-testid="assess-box-review-model"
        />
        <datalist id={listId}>
          {(picked?.models ?? []).map((m) => (
            <option key={m.id} value={m.id}>
              {m.label}
            </option>
          ))}
        </datalist>
      </div>
      {picked && (
        <p className={`m-0 text-[11.5px] ${picked.key === "ready" ? "text-fg-3" : "text-warn"}`} data-testid="assess-box-review-key">
          {boxReviewKeyWords(picked)}
        </p>
      )}
      {offer && (
        <div className="space-y-1">
          <p className="m-0 text-[11.5px] text-fg-3" data-testid="assess-box-review-profile">
            {`The review profile ${offer.profile.name} is not on the node yet. It links ${offer.secret ?? "the key"} and reaches only ${offer.host}. Linking a key is your action: this makes the profile; it does not read the key.`}
          </p>
          <Button size="sm" variant="secondary" loading={offering} onClick={() => onOffer(offer.id)} data-testid="assess-box-review-offer">
            Create the review profile
          </Button>
        </div>
      )}
      {offerWords && (
        <p className="m-0 text-fg-2" data-testid="assess-box-review-offer-words">
          {offerWords}
        </p>
      )}
      {box.review.model && box.review.words && (
        <p className="m-0 text-fg-2" data-testid="assess-box-review-sends">
          {box.review.words}
        </p>
      )}
      {box.review.model && box.review.cost_words && (
        <p className="m-0 text-fg-1" data-testid="assess-box-review-cost">
          {box.review.cost_words}
        </p>
      )}
      <label className="flex min-w-0 cursor-pointer items-start gap-2 rounded-2 border border-warn/40 bg-warn/10 px-2.5 py-2">
        <input type="checkbox" className="mt-0.5" checked={form.reviewConfirm} onChange={(e) => set("reviewConfirm", e.target.checked)} data-testid="assess-box-review-confirm" />
        <span className="min-w-0 text-fg-1">
          {picked
            ? `The selected files, with secret-shaped values replaced and files the detectors flag held back, will be sent to ${picked.host} using my key for it. I understand that provider will see them.`
            : "The selected files will be sent to the provider I pick, using my key for it. I understand that provider will see them."}
        </span>
      </label>
    </section>
  );
}
