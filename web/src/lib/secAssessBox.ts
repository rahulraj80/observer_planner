// secAssessBox is the box assessment's model (W2 of the sandbox build): the shapes
// of the plan's "box" block and of a run row's "box" part, the plan's address, the
// launch body, and the words of a step's result. Pure: no fetch, no React.
//
// Nothing here decides a rule. The server's rules (B1 to B13) say whether a plan
// can start; this file carries the answer and the closed words. A static scan that
// found nothing reads "none reported", never "clean", and a step that ran the
// project's own code reads "observed": evidence from code that could have lied. The
// model review (W3) reads "model comments", labelled as a model's opinion and kept
// apart from findings.
import type { Tone } from "../../../shared/lib/tone.ts";

export const BOX_KIND = "box_assessment";
export const BOX_PROFILES_PATH = "/api/security/assessments/box-profiles";

export type BoxStep = {
  id: string;
  title: string;
  engine?: string;
  where: string;
  trust: string;
  words: string;
  selected: boolean;
  runs: boolean;
  skip?: string;
  skip_why?: string;
  available: boolean;
  phase: number;
};

export type BoxProfile = { name: string; exists: boolean; network?: string; memory_mib?: number; hosts?: string[]; words: string };

export type BoxRequest = {
  steps?: string[];
  sealed?: boolean;
  test_command?: string;
  app_start?: string;
  app_port?: number;
  app_path?: string;
  run_confirm?: boolean;
  dast_accept?: boolean;
  repo_url?: string;
  commit?: string;
  review_model?: string;
  review_confirm?: boolean;
  /** Leaves the extra hosts (Go modules, GitLab, Bitbucket) out of every box of this run. */
  no_extra_hosts?: boolean;
  confirm?: string;
};

/** One host beyond a box's strict list, the box it is for and why (internal/secassess/box_hosts.go). */
export type BoxExtraHost = { host: string; box: string; group: string; why: string };

/** What the plan says about the extra hosts: the ones this run's boxes may reach and why, or that they are off. */
export type BoxExtraHosts = {
  on: boolean;
  off_by_setting?: boolean;
  allowed: BoxExtraHost[];
  withheld?: BoxExtraHost[];
  missing?: BoxExtraHost[];
  repo_unknown?: boolean;
  words: string;
};

/** The extra hosts, as internal/secassess/box_hosts.go names them (a test reads that file). */
export const BOX_EXTRA_HOSTS: readonly string[] = ["proxy.golang.org", "sum.golang.org", "gitlab.com", "bitbucket.org"];

/** Why each extra host is there, as internal/secassess/box_hosts.go says it. */
export const BOX_EXTRA_HOST_WHY: Readonly<Record<string, string>> = {
  "proxy.golang.org": "Go modules for your tests",
  "sum.golang.org": "Go modules for your tests",
  "gitlab.com": "to fetch your repository from GitLab",
  "bitbucket.org": "to fetch your repository from Bitbucket",
};

/**
 * The profile editor's note on a list of hosts that holds extra hosts: which ones and why, and how to
 * switch them off. "" when the list holds none.
 */
export function boxExtraHostsNote(hosts: readonly string[] | undefined): string {
  const order: string[] = [];
  const by: Record<string, string[]> = {};
  for (const raw of hosts ?? []) {
    const h = raw.trim().toLowerCase();
    const why = BOX_EXTRA_HOST_WHY[h];
    if (!why) continue;
    if (!by[why]) {
      by[why] = [];
      order.push(why);
    }
    if (!by[why].includes(h)) by[why].push(h);
  }
  if (order.length === 0) return "";
  const parts = order.map((why) => `${by[why].join(", ")} (${why})`).join("; ");
  return `Allowed: ${parts}. A box assessment uses each only where it applies; switch them off for one run in its plan, or for every run in Settings, Code security.`;
}

/** The setting that switches the extra hosts off for every run. */
export const BOX_EXTRA_HOSTS_SETTING = "security.assessments.box_extra_hosts";

/** Whether h is one of the extra hosts. */
export function boxIsExtraHost(h: string): boolean {
  return BOX_EXTRA_HOSTS.includes(h.trim().toLowerCase());
}

/** The hosts a box of the plan reaches: its profile's, without the extra hosts this run does not allow it. */
export function boxReachedHosts(box: Pick<BoxPlan, "extra_hosts">, which: "run" | "fetch", profileHosts: readonly string[] | undefined): string[] {
  const allowed = (box.extra_hosts?.allowed ?? []).filter((e) => e.box === which).map((e) => e.host);
  return (profileHosts ?? []).filter((h) => !boxIsExtraHost(h) || allowed.includes(h.trim().toLowerCase()));
}

/** The plan's sentence on the extra hosts. */
export function boxExtraHostsWords(box: Pick<BoxPlan, "extra_hosts">): string {
  return box.extra_hosts?.words ?? "";
}

/** One model a provider suggests. */
export type BoxReviewModel = { id: string; label: string };

/** One review provider as the picker shows it: where its key stands on the node, never a key. */
export type BoxReviewProvider = {
  id: string;
  title: string;
  host: string;
  secret?: string;
  free?: boolean;
  models: BoxReviewModel[];
  /** "ready", "missing", "plain", "wrong_host" or "unsupported". */
  key: string;
  key_words: string;
  profile: BoxProfile;
  can_offer_profile: boolean;
};

/** The plan's review block: the choice as the server read it, what it sends and what it costs. */
export type BoxReviewPlan = {
  model?: string;
  provider?: string;
  host?: string;
  model_id?: string;
  words: string;
  cost_words?: string;
  paid?: boolean;
  free?: boolean;
  priced?: boolean;
  max_usd?: number;
  providers: BoxReviewProvider[];
  limits: string[];
};

/** The plan's "box" block. */
export type BoxPlan = {
  available: boolean;
  connected: boolean;
  node?: string;
  request: BoxRequest;
  steps: BoxStep[];
  scan: BoxProfile;
  run: BoxProfile;
  fetch: BoxProfile;
  can_offer_profiles: boolean;
  sealed_offered: boolean;
  upload: { files: number; bytes: number; excluded: number; refused?: string };
  scope_key?: string;
  plan_memory_mib?: number;
  minutes: number;
  daily_minutes: number;
  used_minutes: number;
  scan_box: boolean;
  run_box: boolean;
  fetch_box: boolean;
  review_box: boolean;
  review: BoxReviewPlan;
  /** The extra hosts this run's boxes may reach and why (absent from an older daemon). */
  extra_hosts?: BoxExtraHosts;
  tier: string;
  measures: string[];
  remote_clone_allowed: boolean;
};

export type BoxStepRow = {
  step: string;
  status: string;
  reason?: string;
  words: string;
  findings: number;
  ignored?: number;
  engine?: string;
  version?: string;
  /** The review step's: the model, how many model comments were kept (never findings) and what the call cost. */
  model?: string;
  comments?: number;
  cost_words?: string;
  /** What the model's host said when it refused the request: its status and a short excerpt of its error (never the key). */
  host_words?: string;
  /** How many files the step read, or for the review how many it showed the model. */
  files?: number;
};

/** A box run's part of the runs list. */
export type AssessBoxRun = {
  phase: string;
  planned: string[];
  done: number;
  current?: string;
  live: boolean;
  source: string;
  repo?: string;
  commit?: string;
  tier: string;
  isolation?: string;
  files: number;
  bytes: number;
  excluded: number;
  /** The most files any scanning step read: the true count of a run whose steps ran on this machine (files, the upload into a box, is then 0). */
  scanned?: number;
  results: BoxStepRow[];
  stop_why?: string;
  stop_words?: string;
  boxes_gone: boolean;
  started_at: string;
  ended_at?: string;
};

/** What the dialog's form holds. source says whether the files come from the project's folder or from a repository at one commit. */
export type BoxForm = {
  source: "folder" | "repo";
  steps: string[];
  sealed: boolean;
  testCommand: string;
  appStart: string;
  appPort: string;
  appPath: string;
  runConfirm: boolean;
  dastAccept: boolean;
  repoUrl: string;
  commit: string;
  /** The model review: the provider's id, the model id and the tick that the selected files go to that provider. */
  reviewProvider: string;
  reviewModel: string;
  reviewConfirm: boolean;
  /** The person's choice to leave the extra hosts out of this run. */
  noExtraHosts: boolean;
};

/** The model review step's id. */
export const BOX_REVIEW_STEP = "review";

/** The steps a plan with no choice runs (the server's default steps). Dependencies and Infrastructure code do not run in a box in this version. */
export const BOX_DEFAULT_STEPS: readonly string[] = ["sast", "secrets"];

/** The build phase that marks a step this version does not run in a box (the server's Phase 5). */
export const BOX_NOT_IN_BOX_PHASE = 5;

export const BOX_FORM_EMPTY: BoxForm = {
  source: "folder",
  steps: [...BOX_DEFAULT_STEPS],
  sealed: false,
  testCommand: "",
  appStart: "",
  appPort: "",
  appPath: "",
  runConfirm: false,
  dastAccept: false,
  repoUrl: "",
  commit: "",
  reviewProvider: "",
  reviewModel: "",
  reviewConfirm: false,
  noExtraHosts: false,
};

/** The steps that start the project's own code (they need a run box and a tick). */
export const BOX_RUN_STEPS: readonly string[] = ["tests", "dast"];

export function boxRunsCode(steps: readonly string[]): boolean {
  return steps.some((s) => BOX_RUN_STEPS.includes(s));
}

/** Whether the form asks for the model review. */
export function boxReviews(form: Pick<BoxForm, "steps">): boolean {
  return form.steps.includes(BOX_REVIEW_STEP);
}

/** The model the form names, as the server reads it ("provider:model"); "" until both are typed. */
export function boxReviewModelParam(form: Pick<BoxForm, "reviewProvider" | "reviewModel">): string {
  const p = form.reviewProvider.trim();
  const m = form.reviewModel.trim();
  return p && m ? `${p}:${m}` : "";
}

/** The plan's address: one GET of the kind's plan with the choices as typed. A field a chosen step does not use is not sent. */
export function boxPlanPath(base: string, projectHash: string, form: BoxForm, nonce: string): string {
  const q = new URLSearchParams({ kind: BOX_KIND, project: projectHash });
  q.set("steps", form.steps.join(","));
  if (form.sealed) q.set("sealed", "1");
  if (form.steps.includes("tests") && form.testCommand.trim()) q.set("test_command", form.testCommand.trim());
  if (form.steps.includes("dast")) {
    if (form.appStart.trim()) q.set("app_start", form.appStart.trim());
    if (form.appPort.trim()) q.set("app_port", form.appPort.trim());
    if (form.appPath.trim()) q.set("app_path", form.appPath.trim());
  }
  if (boxRunsCode(form.steps) && form.runConfirm) q.set("run_confirm", "1");
  if (form.steps.includes("dast") && form.dastAccept) q.set("dast_accept", "1");
  if (form.source === "repo") {
    if (form.repoUrl.trim()) q.set("repo_url", form.repoUrl.trim());
    if (form.commit.trim()) q.set("commit", form.commit.trim());
  }
  if (boxReviews(form)) {
    const m = boxReviewModelParam(form);
    if (m) q.set("review_model", m);
    if (form.reviewConfirm) q.set("review_confirm", "1");
  }
  if (form.noExtraHosts) q.set("no_extra_hosts", "1");
  q.set("n", nonce);
  return `${base}?${q.toString()}`;
}

/** The launch body: the same choices, confirmed by the upload scope key the plan showed. */
export function boxLaunchBody(projectHash: string, runId: string, form: BoxForm, scopeKey: string): Record<string, unknown> {
  const box: BoxRequest = { steps: form.steps, confirm: scopeKey };
  if (form.sealed) box.sealed = true;
  if (form.steps.includes("tests") && form.testCommand.trim()) box.test_command = form.testCommand.trim();
  if (form.steps.includes("dast")) {
    if (form.appStart.trim()) box.app_start = form.appStart.trim();
    const port = Number.parseInt(form.appPort.trim(), 10);
    if (Number.isFinite(port)) box.app_port = port;
    if (form.appPath.trim()) box.app_path = form.appPath.trim();
  }
  if (boxRunsCode(form.steps) && form.runConfirm) box.run_confirm = true;
  if (form.steps.includes("dast") && form.dastAccept) box.dast_accept = true;
  if (form.source === "repo") {
    if (form.repoUrl.trim()) box.repo_url = form.repoUrl.trim();
    if (form.commit.trim()) box.commit = form.commit.trim();
  }
  if (boxReviews(form)) {
    const m = boxReviewModelParam(form);
    if (m) box.review_model = m;
    if (form.reviewConfirm) box.review_confirm = true;
  }
  if (form.noExtraHosts) box.no_extra_hosts = true;
  return { assessment: BOX_KIND, project_root_hash: projectHash, run_id: runId, box };
}

/** The profiles this plan's boxes are made from that are not on the node yet, in the order the page lists them. The fetch profile counts only for a repository. */
export function boxMissingProfiles(box: BoxPlan, form: BoxForm): BoxProfile[] {
  const out: BoxProfile[] = [];
  if (!box.scan.exists) out.push(box.scan);
  if (!box.run.exists) out.push(box.run);
  if (form.source === "repo" && !box.fetch.exists) out.push(box.fetch);
  return out;
}

/** The provider the form picked, as the plan lists it (undefined until one is picked). */
export function boxReviewProvider(box: BoxPlan, form: Pick<BoxForm, "reviewProvider">): BoxReviewProvider | undefined {
  return box.review.providers.find((p) => p.id === form.reviewProvider);
}

/** The providers a review box can call: the ones whose models need no key and answer only the provider's own client are listed by the server but not offered. */
export function boxReviewChoices(box: BoxPlan): BoxReviewProvider[] {
  return box.review.providers.filter((p) => !p.free);
}

/** What the review needs from the person before it can start, in one sentence ("" when nothing is missing). */
export function boxReviewWaiting(box: BoxPlan, form: BoxForm): string {
  if (!boxReviews(form)) return "";
  if (!form.reviewProvider) return "Pick the provider of the model that writes the review.";
  if (!form.reviewModel.trim()) return "Pick or type the model that writes the review.";
  const p = boxReviewProvider(box, form);
  if (p && !form.reviewConfirm) return `Tick that the selected files go to ${p.host}.`;
  return "";
}

/** Whether the picked provider's review profile is missing and can be made now (the key is bound to its host). */
export function boxReviewProfileOffer(box: BoxPlan, form: BoxForm): BoxReviewProvider | undefined {
  if (!boxReviews(form)) return undefined;
  const p = boxReviewProvider(box, form);
  return p && p.can_offer_profile ? p : undefined;
}

/** The sentence under the model picker: where the key stands, so a person knows what to do next. */
export function boxReviewKeyWords(p: BoxReviewProvider | undefined): string {
  return p ? p.key_words : "";
}

/** One profile the daemon made, found or could not make (the answer of the profile offer). */
export type BoxProfileOffer = { name: string; created?: boolean; existed?: boolean; problem?: string; left?: string[]; added?: string[]; updated?: boolean };

/** What creating the profiles did, in one paragraph: a profile made without the hosts the organization's network list does not allow says which, so the plan's hosts are no surprise. */
export function boxProfileOfferWords(profiles: BoxProfileOffer[] | null | undefined): string {
  return (profiles ?? [])
    .map((p) => {
      if (p.problem) return `${p.name}: ${p.problem}`;
      if (p.created && p.left && p.left.length > 0) return `${p.name}: created without ${p.left.join(", ")}, which your organization's network list does not allow. A box from it reaches only the other hosts.`;
      if (p.updated && p.added && p.added.length > 0) {
        const left = p.left && p.left.length > 0 ? ` Left out ${p.left.join(", ")}, which your organization's network list does not allow.` : "";
        return `${p.name}: was already there; added ${p.added.join(", ")}. A run uses each only where it applies, and you can switch them off.${left}`;
      }
      if (p.left && p.left.length > 0) return `${p.name}: was already there; it does not reach ${p.left.join(", ")}, which your organization's network list does not allow.`;
      return p.created ? `${p.name}: created.` : `${p.name}: was already there.`;
    })
    .join(" ");
}

/** Whether a step is one this version does not run in a box (it is shown, not offered). */
export function boxStepNotInBox(s: Pick<BoxStep, "phase">): boolean {
  return s.phase === BOX_NOT_IN_BOX_PHASE;
}

/** The sentence under the repository inputs: what the fetch does and which hosts it reaches. */
export function boxFetchWords(box: BoxPlan): string {
  const hosts = boxReachedHosts(box, "fetch", box.fetch.hosts);
  const reach = hosts.length > 0 ? `a box that reaches only ${hosts.join(", ")}` : "a box that reaches only the git hosts you listed";
  return `Observer fetches that commit in ${reach}, brings the files back, deletes that box, then copies them into the scan box, which has no network. None of the repository's code runs in the fetch box.`;
}

/** The sentence about what the run box can reach: the network the node derives for its profile, so a host added to the profile is a host the box reaches. */
export function boxRunReachWords(box: BoxPlan): string {
  const hosts = boxReachedHosts(box, "run", box.run.hosts);
  if (box.run.network === "open") return "The run box reaches the whole internet, because its profile allows it.";
  if (hosts.length === 0) return "The run box reaches no host.";
  return `The run box reaches only ${hosts.join(", ")}.`;
}

/** A launch an agent asked for is held until a person confirms it. */
export function boxHeld(answer: unknown): boolean {
  return typeof answer === "object" && answer !== null && (answer as { code?: unknown }).code === "confirm_required";
}

export const BOX_HELD_WORDS = "An agent asked for this launch, so it is held. Nothing started. Confirm it on the Terminals page, or start it yourself here.";

/** Whether a kind row is the box assessment. */
export function isBoxKind(k: { box?: boolean } | undefined): boolean {
  return k?.box === true;
}

// ---- words ----

/** The tone of a step's status. There is no "clean" and no "passed": the strongest word is that nothing was reported. */
export function boxStatusTone(status: string): Tone {
  switch (status) {
    case "found":
      return "warn";
    case "none_reported":
      return "info";
    case "observed":
      return "neutral";
    case "reviewed":
      return "info";
    case "unknown":
      return "warn";
    default:
      return "neutral";
  }
}

export const BOX_STATUS_LABEL: Readonly<Record<string, string>> = {
  found: "Findings",
  none_reported: "None reported",
  unknown: "Unknown",
  not_run: "Not run",
  observed: "Observed",
  reviewed: "Model review",
};

export function boxStatusLabel(status: string): string {
  return BOX_STATUS_LABEL[status] ?? status.replaceAll("_", " ");
}

/** One line for the card's run row: where the run is, in closed words. */
export function boxRunLine(b: AssessBoxRun): string {
  if (b.live) {
    const total = b.planned.length;
    return b.current ? `Running ${b.current} (${b.done} of ${total} steps done)` : `Running (${b.done} of ${total} steps done)`;
  }
  const found = b.results.reduce((n, r) => n + (r.status === "found" ? r.findings : 0), 0);
  const unknown = b.results.filter((r) => r.status === "unknown" || r.status === "not_run").length;
  const comments = b.results.reduce((n, r) => n + (r.status === "reviewed" ? (r.comments ?? 0) : 0), 0);
  const parts = [`${b.results.length} ${b.results.length === 1 ? "step" : "steps"}`];
  if (found > 0) parts.push(`${found} ${found === 1 ? "finding" : "findings"}`);
  if (comments > 0) parts.push(`${comments} model ${comments === 1 ? "comment" : "comments"}, not findings`);
  if (unknown > 0) parts.push(`${unknown} not counted`);
  return parts.join(", ");
}

/** boxFilesLine is the sentence under a box run that is over about its files: the upload when one was made, else how many files the scanners read on this machine and that none were copied; "" when neither is known. */
export function boxFilesLine(b: Pick<AssessBoxRun, "live" | "files" | "bytes" | "excluded" | "scanned">): string {
  if (b.live) return "";
  if (b.files > 0) return `${b.files} files (${boxBytes(b.bytes)}) were copied, ${b.excluded} kept out.`;
  const n = b.scanned ?? 0;
  return n > 0 ? `${n} ${n === 1 ? "file was" : "files were"} read on this machine. None were copied.` : "";
}

/** boxStepFilesWords says how many files a step read; for the review, how many it showed the model. "" when unknown. */
export function boxStepFilesWords(r: Pick<BoxStepRow, "step" | "files">): string {
  const n = r.files ?? 0;
  if (n <= 0) return "";
  const noun = n === 1 ? "file" : "files";
  return r.step === "review" ? `${n} ${noun} shown to the model` : `${n} ${noun} read`;
}

/** Where a run's files came from: the project's folder, or a repository at one commit (the commit shown in short form; the full one is in the report). */
export function boxSourceLine(b: Pick<AssessBoxRun, "source" | "repo" | "commit">): string {
  if (b.source !== "repository") return "Files from the project's folder.";
  const commit = (b.commit ?? "").slice(0, 12);
  return `Files from ${b.repo || "a repository"}${commit ? ` at commit ${commit}` : ""}.`;
}

/** The sentence under a box run that is over: the boxes are gone, or the page says what to look at. */
export function boxGoneWords(b: AssessBoxRun): string {
  if (b.live) return "";
  return b.boxes_gone ? "Every box this run made was deleted." : "A box is not confirmed deleted. See Terminals, Sandboxes, leftovers.";
}

export function boxMiB(n: number | undefined): string {
  if (!n) return "";
  return n % 1024 === 0 ? `${n / 1024} GiB` : `${n} MiB`;
}

export function boxBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KiB`;
  return `${(n / 1024 / 1024).toFixed(1)} MiB`;
}
