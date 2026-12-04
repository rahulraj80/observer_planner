// Component tests of the box assessment's screens (W2), rendered with
// react-dom/server under node's test runner (scripts/test-components.mjs, no DOM):
// the card on the Code security Overview, the plan dialog for a folder and for a
// repository at one commit, and a run's detail. A click cannot be simulated here;
// what a click sends is the pure functions of src/lib/secAssessBox.test.ts.

import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { renderToStaticMarkup } from "react-dom/server";
import { MemoryRouter } from "react-router-dom";
import { BoxAssessCard } from "@/components/secassess/BoxAssessCard";
import { AssessBoxPlan } from "@/components/secassess/AssessBoxPlan";
import { AssessBoxRunDetail } from "@/components/secassess/AssessBoxRunDetail";
import { apiCache } from "@/lib/useApi";
import type { SecurityProject } from "@/lib/codeSecurity";
import { clearanceRegExp, parseClearanceList } from "@/lib/secAssessBanned";
import { ASSESS_LIST_PATH, ASSESS_PLAN_PATH, type AssessList, type AssessPlan } from "@/lib/secAssess";
import { BOX_FORM_EMPTY, boxPlanPath, type AssessBoxRun, type BoxForm, type BoxPlan, type BoxReviewProvider, type BoxStep } from "@/lib/secAssessBox";

const consoleError = console.error;
console.error = (...args: unknown[]) => {
  if (typeof args[0] === "string" && args[0].includes("useLayoutEffect does nothing on the server")) return;
  consoleError(...args);
};

const project = { project_root_hash: "h1", name: "api", root_path: "/home/u/api", active: true } as SecurityProject;

const step = (id: string, title: string, over: Partial<BoxStep> = {}): BoxStep => ({
  id,
  title,
  where: "scan_box",
  trust: "scan",
  words: `${title} words`,
  selected: false,
  runs: false,
  available: true,
  phase: 1,
  ...over,
});

function boxPlan(over: Partial<BoxPlan> = {}): BoxPlan {
  return {
    available: true,
    connected: true,
    request: {},
    steps: [
      step("sast", "Code rules", { selected: true, runs: true }),
      step("sca", "Dependencies", { phase: 7, selected: false, available: false, skip_why: "The vulnerability data for PyPI is not installed on this machine (observer security scan db refresh)." }),
      step("iac", "Infrastructure code", { phase: 7, selected: false, runs: false }),
      step("secrets", "Secrets in files", { where: "daemon", selected: true, runs: true }),
      step("tests", "Tests", { where: "run_box", trust: "observed", phase: 2 }),
      step("dast", "App scan", { where: "run_box", trust: "observed", phase: 3 }),
      step("review", "Model review", { where: "review_box", trust: "model", phase: 6 }),
    ],
    scan: { name: "assess-scan", exists: true, words: "Vault, no network" },
    run: { name: "assess-run", exists: true, network: "limited", hosts: ["pypi.org"], words: "package hosts only" },
    fetch: { name: "assess-fetch", exists: true, hosts: ["github.com"], words: "git hosts only" },
    can_offer_profiles: true,
    sealed_offered: true,
    upload: { files: 3, bytes: 900, excluded: 1 },
    scope_key: "scope-aaaa",
    minutes: 15,
    daily_minutes: 240,
    used_minutes: 0,
    scan_box: true,
    run_box: false,
    fetch_box: false,
    review_box: false,
    review: { words: "", providers: [], limits: [] },
    tier: "Vault",
    measures: ["A scan that finds nothing is reported as none reported."],
    remote_clone_allowed: true,
    ...over,
  };
}

function planAnswer(box: BoxPlan, over: Partial<AssessPlan> = {}): AssessPlan {
  return { ok: true, run_id: "0123456789abcdef", box, ...over } as unknown as AssessPlan;
}

async function seed(form: BoxForm, answer: AssessPlan) {
  await apiCache.fetch(boxPlanPath(ASSESS_PLAN_PATH, "h1", form, "t"), async () => answer);
}

function dialog(form: BoxForm): string {
  return renderToStaticMarkup(
    <MemoryRouter>
      <AssessBoxPlan projects={[project]} onClose={() => {}} readKey="t" initialForm={form} />
    </MemoryRouter>,
  );
}

test("the plan for a folder offers the scan steps; Dependencies and Infrastructure code can be ticked and say why one is unavailable", async () => {
  await seed(BOX_FORM_EMPTY, planAnswer(boxPlan()));
  const html = dialog(BOX_FORM_EMPTY);
  assert.match(html, /data-testid="assess-box-plan"/);
  assert.match(html, /data-testid="assess-box-source-folder"/);
  // The default steps are ticked; Dependencies and Infrastructure code are offered, unticked, and can be ticked.
  assert.match(html, /<input[^>]*checked=""[^>]*data-testid="assess-box-step-sast"|<input[^>]*data-testid="assess-box-step-sast"[^>]*checked=""/);
  for (const id of ["sca", "iac"]) {
    assert.match(html, new RegExp(`<input[^>]*data-testid="assess-box-step-${id}"`));
    assert.doesNotMatch(html, new RegExp(`<input[^>]*disabled=""[^>]*data-testid="assess-box-step-${id}"|<input[^>]*data-testid="assess-box-step-${id}"[^>]*disabled=""`));
  }
  // An unavailable step says why where it is listed; one that could run says nothing.
  assert.match(html, /data-testid="assess-box-skip-sca"[^>]*>The vulnerability data for PyPI is not installed on this machine/);
  assert.doesNotMatch(html, /data-testid="assess-box-skip-iac"/);
  assert.doesNotMatch(html, /data-testid="assess-box-repo-url"/);
  assert.doesNotMatch(html, /data-testid="assess-box-code-ticks"/);
  assert.match(html, /3 files, 900 B; 1 kept out/);
  // A scan with nothing to say never reads as clean.
  assert.doesNotMatch(html, /\bclean\b|\bpassed\b|verified/i);
});

test("the repository source shows its inputs and the fetch sentence, and asks for both before it can start", async () => {
  const form: BoxForm = { ...BOX_FORM_EMPTY, source: "repo" };
  await seed(form, planAnswer(boxPlan({ fetch_box: true, minutes: 25 })));
  const html = dialog(form);
  assert.match(html, /data-testid="assess-box-repo-url"/);
  assert.match(html, /data-testid="assess-box-commit"/);
  assert.match(html, /Observer fetches that commit in a box that reaches only github\.com/);
  assert.match(html, /None of the repository&#x27;s code runs in the fetch box/);
  assert.match(html, /The repository&#x27;s files, without its \.git folder/);
  assert.doesNotMatch(html, /3 files, 900 B/);
  assert.match(html, /Type the repository address and the full commit\./);
});

test("a repository is not offered while cloning into a box is off, and the page says how to turn it on", async () => {
  await seed(BOX_FORM_EMPTY, planAnswer(boxPlan({ remote_clone_allowed: false })));
  const html = dialog(BOX_FORM_EMPTY);
  assert.match(html, /<input[^>]*disabled=""[^>]*data-testid="assess-box-source-repo"|<input[^>]*data-testid="assess-box-source-repo"[^>]*disabled=""/);
  assert.match(html, /data-testid="assess-box-repo-off"/);
  assert.match(html, /Terminals, Settings, Sandbox isolation/);
});

test("steps that run the project's code show both ticks and the plan waits for them", async () => {
  const form: BoxForm = { ...BOX_FORM_EMPTY, steps: ["sast", "tests", "dast"], testCommand: "make test", appStart: "python3 app.py", appPort: "5000" };
  await seed(form, planAnswer(boxPlan({ run_box: true, minutes: 45 })));
  const html = dialog(form);
  assert.match(html, /data-testid="assess-box-code-ticks"/);
  assert.match(html, /data-testid="assess-box-run-confirm"/);
  assert.match(html, /data-testid="assess-box-dast-accept"/);
  assert.match(html, /what it says is evidence and not a result/);
  assert.match(html, /data-testid="assess-box-run-reach"[^>]*>The run box reaches only pypi\.org\./);
  assert.match(html, /Tick that you understand the project&#x27;s code will run in a box\./);
  assert.match(html, /data-testid="assess-box-test-command"/);
  assert.match(html, /data-testid="assess-box-app-start"/);
});

test("a missing profile is listed with the offer; the fetch profile only for a repository", async () => {
  const missing = boxPlan({ fetch: { name: "assess-fetch", exists: false, words: "git hosts only" } });
  await seed(BOX_FORM_EMPTY, planAnswer(missing, { ok: true }));
  assert.doesNotMatch(dialog(BOX_FORM_EMPTY), /assess-box-profiles/);
  const repo: BoxForm = { ...BOX_FORM_EMPTY, source: "repo" };
  await seed(repo, planAnswer(missing, { ok: false, reason: "The sandbox profile does not exist." } as Partial<AssessPlan>));
  const html = dialog(repo);
  assert.match(html, /data-testid="assess-box-profiles"/);
  assert.match(html, /assess-fetch: git hosts only/);
  assert.match(html, /data-testid="assess-box-offer"/);
});

test("a refused plan prints the server's reason beside the disabled Start button", async () => {
  await seed(BOX_FORM_EMPTY, planAnswer(boxPlan(), { ok: false, reason: "The sandbox profile \"assess-fetch\" links 1 secret(s)." } as Partial<AssessPlan>));
  const html = dialog(BOX_FORM_EMPTY);
  assert.match(html, /links 1 secret\(s\)/);
  assert.match(html, /<button[^>]*disabled=""[^>]*>[^<]*(<[^>]*>)*[^<]*Start the run/);
});

function boxRun(over: Partial<AssessBoxRun> = {}): AssessBoxRun {
  return {
    phase: "ended",
    planned: ["sast", "secrets"],
    done: 2,
    live: false,
    source: "folder",
    tier: "Vault",
    isolation: "Vault",
    files: 3,
    bytes: 900,
    excluded: 1,
    results: [
      { step: "sast", status: "found", words: "Opengrep reported findings.", findings: 1, engine: "Opengrep", version: "1.30.1" },
      { step: "secrets", status: "none_reported", words: "Nothing was reported.", findings: 0 },
      { step: "tests", status: "observed", words: "It ran; what it printed is evidence only.", findings: 0 },
    ],
    boxes_gone: true,
    started_at: "2026-12-03T00:00:00Z",
    ...over,
  };
}

test("a run's detail uses none reported and observed, never clean or passed", () => {
  const html = renderToStaticMarkup(<AssessBoxRunDetail box={boxRun()} />);
  assert.match(html, />Findings</);
  assert.match(html, />None reported</);
  assert.match(html, />Observed</);
  assert.match(html, /Files from the project&#x27;s folder\./);
  assert.match(html, /Every box this run made was deleted\./);
  assert.doesNotMatch(html, /\bclean\b|\bpassed\b|verified/i);
});

test("a repository run names the address and the short commit; an undeleted box says where to look", () => {
  const html = renderToStaticMarkup(<AssessBoxRunDetail box={boxRun({ source: "repository", repo: "https://github.com/acme/app", commit: "b".repeat(40), boxes_gone: false })} />);
  assert.match(html, new RegExp(`Files from https://github\\.com/acme/app at commit ${"b".repeat(12)}\\.`));
  assert.doesNotMatch(html, new RegExp("b".repeat(13)));
  assert.match(html, /A box is not confirmed deleted\./);
});

test("the card lists recent box runs and its Start is on the Overview", async () => {
  const list: AssessList = {
    kinds: [{ id: "box_assessment", title: "Assess in a box", box: true, launchable: true } as unknown as AssessList["kinds"][number]],
    runs: [
      {
        id: "20261203-ab12cd",
        created_at: "2026-12-03T00:00:00Z",
        kind: "box_assessment",
        kind_title: "Assess in a box",
        project_root_hash: "h1",
        project_name: "api",
        state: "findings_ready",
        files: { report: true, sarif: true, commands: false },
        report_bytes: 10,
        box: boxRun(),
      } as unknown as AssessList["runs"][number],
    ],
    import_available: true,
    launch: true,
  };
  await apiCache.fetch(ASSESS_LIST_PATH, async () => list);
  const html = renderToStaticMarkup(
    <MemoryRouter>
      <BoxAssessCard projects={[project]} />
    </MemoryRouter>,
  );
  assert.match(html, /data-testid="assess-box-card"/);
  assert.match(html, /data-testid="assess-box-start"/);
  assert.equal((html.match(/data-testid="assess-box-run"/g) ?? []).length, 1);
  assert.match(html, /Copy a project, or a repository at one commit/);
  const overview = readFileSync(new URL("../../../src/pages/codesecurity/OverviewTab.tsx", import.meta.url), "utf8");
  assert.match(overview, /<BoxAssessCard projects=\{projects\} \/>/);
});

// No sentence the screens print reads as a clearance: the shared list of words and
// phrases (internal/secassess/testdata/clearance_words.json) is screened over the
// rendered text of the card, the plan for a folder, a repository and a run that runs
// code, and a run's detail.
test("no sentence the box screens print reads as a clearance", async () => {
  const banned = clearanceRegExp(parseClearanceList(readFileSync(new URL("../../../../internal/secassess/testdata/clearance_words.json", import.meta.url), "utf8")));
  const repo: BoxForm = { ...BOX_FORM_EMPTY, source: "repo", repoUrl: "https://github.com/acme/app", commit: "a".repeat(40) };
  const code: BoxForm = { ...BOX_FORM_EMPTY, steps: ["sast", "tests", "dast"], testCommand: "make test", appStart: "python3 app.py", appPort: "5000" };
  await seed(BOX_FORM_EMPTY, planAnswer(boxPlan()));
  await seed(repo, planAnswer(boxPlan({ fetch_box: true })));
  await seed(code, planAnswer(boxPlan({ run_box: true })));
  const texts = [
    dialog(BOX_FORM_EMPTY),
    dialog(repo),
    dialog(code),
    renderToStaticMarkup(<AssessBoxRunDetail box={boxRun()} />),
    renderToStaticMarkup(<AssessBoxRunDetail box={boxRun({ source: "repository", repo: "https://github.com/acme/app", commit: "c".repeat(40) })} />),
  ].map((h) => h.replace(/<[^>]+>/g, " "));
  for (const t of texts) {
    // The plan's measures and step words come from the server in these tests; the sample ones are ours.
    assert.doesNotMatch(t, banned);
  }
});

const nvidia = (over: Partial<BoxReviewProvider> = {}): BoxReviewProvider => ({
  id: "nvidia",
  title: "NVIDIA API catalog",
  host: "integrate.api.nvidia.com",
  secret: "NVIDIA_API_KEY",
  models: [{ id: "nvidia/nemotron-3.5-lightning-30b-a3b", label: "Nemotron 3.5 Lightning" }],
  key: "ready",
  key_words: "The key NVIDIA_API_KEY is bound to integrate.api.nvidia.com: the box sees a placeholder.",
  profile: { name: "assess-review-nvidia", exists: true, words: "On the node" },
  can_offer_profile: false,
  ...over,
});

const reviewPlan = (over: Partial<BoxPlan> = {}, providers: BoxReviewProvider[] = [nvidia()]) =>
  boxPlan({
    review_box: true,
    scan_box: false,
    minutes: 10,
    steps: boxPlan().steps.map((s) => (s.id === "review" ? { ...s, selected: true, runs: true } : s)),
    review: {
      model: "nvidia:nvidia/nemotron-3.5-lightning-30b-a3b",
      provider: "nvidia",
      host: "integrate.api.nvidia.com",
      model_id: "nvidia/nemotron-3.5-lightning-30b-a3b",
      words: "Up to 60 files, at most 160 KiB of text, go to integrate.api.nvidia.com from a separate review box.",
      cost_words: "Paid: NVIDIA API catalog bills your key. At most about $0.0016 by Observer's price table.",
      paid: true,
      priced: true,
      providers: [...providers, { ...nvidia({ id: "zen-free", title: "OpenCode Zen free models", host: "opencode.ai", free: true, key: "unsupported", key_words: "A review box cannot call these." }) }],
      limits: ["A model wrote the review section."],
    },
    ...over,
  });

const reviewForm: BoxForm = {
  ...BOX_FORM_EMPTY,
  steps: ["review"],
  reviewProvider: "nvidia",
  reviewModel: "nvidia/nemotron-3.5-lightning-30b-a3b",
};

test("the model review is a step of its own that needs a provider, a model and a tick, and says where the files go and what it costs", async () => {
  await seed(reviewForm, planAnswer(reviewPlan()));
  const html = dialog(reviewForm);
  assert.match(html, /data-testid="assess-box-review"/);
  assert.match(html, /The review is the model&#x27;s opinion/);
  assert.match(html, /kept apart from the scanners&#x27; findings/);
  assert.match(html, /uses a model key only for the model review below/);
  // The providers: the free one a box cannot call is not offered.
  assert.match(html, /data-testid="assess-box-review-provider"/);
  assert.match(html, />NVIDIA API catalog</);
  assert.doesNotMatch(html, />OpenCode Zen free models</);
  assert.match(html, /data-testid="assess-box-review-key"[^>]*>The key NVIDIA_API_KEY is bound to integrate\.api\.nvidia\.com: the box sees a placeholder\./);
  assert.match(html, /data-testid="assess-box-review-cost"[^>]*>Paid: NVIDIA API catalog bills your key/);
  assert.match(html, /data-testid="assess-box-review-sends"[^>]*>Up to 60 files/);
  assert.match(html, /data-testid="assess-box-review-confirm"/);
  assert.match(html, /will be sent to integrate\.api\.nvidia\.com using my key for it/);
  // Start waits for the tick.
  assert.match(html, /Tick that the selected files go to integrate\.api\.nvidia\.com\./);
  assert.match(html, /<button[^>]*disabled=""[^>]*>[^<]*(<[^>]*>)*[^<]*Start the run/);
  // A key is never typed on this page.
  assert.doesNotMatch(html, /type="password"|api[ _-]?key"? *=/i);
});

test("a model review that has its tick can start, and a plan without the step shows no review section", async () => {
  const ticked: BoxForm = { ...reviewForm, reviewConfirm: true };
  await seed(ticked, planAnswer(reviewPlan()));
  const html = dialog(ticked);
  assert.doesNotMatch(html, /Tick that the selected files go to/);
  assert.match(html, /<input[^>]*checked=""[^>]*data-testid="assess-box-review-confirm"|<input[^>]*data-testid="assess-box-review-confirm"[^>]*checked=""/);
  await seed(BOX_FORM_EMPTY, planAnswer(boxPlan()));
  const plain = dialog(BOX_FORM_EMPTY);
  assert.doesNotMatch(plain, /data-testid="assess-box-review"/);
  assert.match(plain, /and uses no model key\./);
});

test("a missing review profile is offered only when the key is ready; a key that is not ready says what to do", async () => {
  const noProfile = nvidia({ can_offer_profile: true, profile: { name: "assess-review-nvidia", exists: false, words: "Not on the node yet." } });
  await seed(reviewForm, planAnswer(reviewPlan({}, [noProfile]), { ok: false, reason: "The sandbox profile \"assess-review-nvidia\" does not exist on the node yet." } as Partial<AssessPlan>));
  let html = dialog(reviewForm);
  assert.match(html, /data-testid="assess-box-review-offer"/);
  assert.match(html, /Linking a key is your action: this makes the profile; it does not read the key/);
  assert.match(html, /does not exist on the node yet/);
  const missing = nvidia({ key: "missing", key_words: "The node has no secret named NVIDIA_API_KEY. Add it in the SandHold portal.", can_offer_profile: false });
  await seed(reviewForm, planAnswer(reviewPlan({}, [missing]), { ok: false, reason: "The node has no secret named NVIDIA_API_KEY." } as Partial<AssessPlan>));
  html = dialog(reviewForm);
  assert.doesNotMatch(html, /data-testid="assess-box-review-offer"/);
  assert.match(html, /The node has no secret named NVIDIA_API_KEY\. Add it in the SandHold portal\./);
});

test("a run's detail says the review is model-generated, counts its comments apart from findings and says what it cost", () => {
  const html = renderToStaticMarkup(
    <AssessBoxRunDetail
      box={boxRun({
        results: [
          { step: "sast", status: "found", words: "1 reported", findings: 1 },
          {
            step: "review",
            status: "reviewed",
            words: "2 model comments (not scanner findings)",
            findings: 0,
            comments: 2,
            model: "nvidia/nemotron-3.5-lightning-30b-a3b",
            cost_words: "Paid: NVIDIA API catalog bills your key for this model. 1000 prompt and 100 reply tokens.",
          },
        ],
      })}
    />,
  );
  assert.match(html, />Model-generated</);
  assert.match(html, />Model review</);
  assert.match(html, /2 model comments \(not scanner findings\)/);
  assert.match(html, /nvidia\/nemotron-3\.5-lightning-30b-a3b/);
  assert.match(html, /data-testid="assess-run-box-cost"[^>]*>Paid: NVIDIA API catalog bills your key/);
  // The review's comments are not counted as findings: the run line and the scan row say one finding, and the line adds the comments apart.
  assert.match(html, /2 steps, 1 finding, 2 model comments, not findings/);
  assert.doesNotMatch(html, /\b[2-9] findings\b/);
});

test("no sentence the review prints reads as a clearance", async () => {
  const banned = clearanceRegExp(parseClearanceList(readFileSync(new URL("../../../../internal/secassess/testdata/clearance_words.json", import.meta.url), "utf8")));
  await seed(reviewForm, planAnswer(reviewPlan({}, [nvidia({ can_offer_profile: true, profile: { name: "assess-review-nvidia", exists: false, words: "Not on the node yet." } })])));
  const ticked: BoxForm = { ...reviewForm, reviewConfirm: true };
  await seed(ticked, planAnswer(reviewPlan()));
  const texts = [
    dialog(reviewForm),
    dialog(ticked),
    renderToStaticMarkup(
      <AssessBoxRunDetail box={boxRun({ results: [{ step: "review", status: "reviewed", words: "2 model comments (not scanner findings)", findings: 0, comments: 2, model: "m", cost_words: "Free: the provider charges nothing for this model." }] })} />,
    ),
  ].map((h) => h.replace(/<[^>]+>/g, " "));
  for (const t of texts) assert.doesNotMatch(t, banned);
});

test("a refused review shows the host's own words, and a run read on this machine says its true file count", () => {
  const html = renderToStaticMarkup(
    <AssessBoxRunDetail
      box={boxRun({
        files: 0,
        bytes: 0,
        excluded: 0,
        scanned: 2179,
        results: [
          { step: "secrets", status: "none_reported", words: "Nothing was reported.", findings: 0, files: 2179 },
          { step: "review", status: "unknown", reason: "model_key_refused", words: "The model's host refused the key.", findings: 0, model: "m", files: 40, host_words: "The host answered HTTP 401 and said: Incorrect API key provided. (invalid_api_key)" },
        ],
      })}
    />,
  );
  assert.match(html, /data-testid="assess-run-box-host"[^>]*>The host answered HTTP 401 and said: Incorrect API key provided\. \(invalid_api_key\)</);
  assert.match(html, /2179 files read/);
  assert.match(html, /40 files shown to the model/);
  assert.match(html, /2179 files were read on this machine\. None were copied\./);
  assert.doesNotMatch(html, /\b0 files were copied/);
  // A run with an upload still says what was copied.
  const up = renderToStaticMarkup(<AssessBoxRunDetail box={boxRun({})} />);
  assert.match(up, /3 files \(900 B\) were copied, 1 kept out\./);
  assert.doesNotMatch(up, /assess-run-box-host/);
});

test("the plan says which extra hosts a box may reach and why, and offers to leave them out of this run", async () => {
  const form: BoxForm = { ...BOX_FORM_EMPTY, steps: ["sast", "tests"], testCommand: "go test ./...", runConfirm: true };
  const go = (host: string) => ({ host, box: "run", group: "go", why: "Go modules for your tests" });
  await seed(
    form,
    planAnswer(
      boxPlan({
        run_box: true,
        run: { name: "assess-run", exists: true, network: "limited", hosts: ["deb.debian.org", "proxy.golang.org", "sum.golang.org"], words: "w" },
        extra_hosts: { on: true, allowed: [go("proxy.golang.org"), go("sum.golang.org")], words: "Allowed: proxy.golang.org, sum.golang.org (Go modules for your tests)." },
      }),
    ),
  );
  const html = dialog(form);
  assert.match(html, /data-testid="assess-box-extra-hosts-words"[^>]*>Allowed: proxy\.golang\.org, sum\.golang\.org \(Go modules for your tests\)\./);
  assert.match(html, /<input[^>]*checked=""[^>]*data-testid="assess-box-extra-hosts-on"|<input[^>]*data-testid="assess-box-extra-hosts-on"[^>]*checked=""/);
  assert.match(html, /Untick to give every box only its strict list for this run/);
  assert.match(html, /The run box reaches only deb\.debian\.org, proxy\.golang\.org, sum\.golang\.org\./);
  // Switched off in Settings: the tick is off and cannot be turned on here, and the plan says where.
  const off: BoxForm = { ...form, testCommand: "go test ./... " };
  await seed(off, planAnswer(boxPlan({ run_box: true, extra_hosts: { on: false, off_by_setting: true, allowed: [], words: "Extra hosts are switched off in Settings." } })));
  const html2 = dialog(off);
  assert.match(html2, /<input[^>]*disabled=""[^>]*data-testid="assess-box-extra-hosts-on"|<input[^>]*data-testid="assess-box-extra-hosts-on"[^>]*disabled=""/);
  assert.doesNotMatch(html2, /<input[^>]*checked=""[^>]*data-testid="assess-box-extra-hosts-on"/);
  assert.match(html2, /data-testid="assess-box-extra-hosts-setting"/);
  // The dialog's tick is the form's noExtraHosts (the address and the body carry it: secAssessBox.test.ts).
  const src = readFileSync(new URL("../../../src/components/secassess/AssessBoxPlan.tsx", import.meta.url), "utf8");
  assert.match(src, /set\("noExtraHosts", !e\.target\.checked\)/);
});

test("the profile editor names the extra hosts a profile reaches and why", () => {
  const src = readFileSync(new URL("../../../src/components/SandholdProfiles.tsx", import.meta.url), "utf8");
  assert.match(src, /data-testid="sandhold-profile-extra-hosts"/);
  assert.match(src, /data-testid="sandhold-profile-editor-extra-hosts"/);
  assert.match(src, /boxExtraHostsNote\(p\.setup\.network\?\.allow\)/);
});
