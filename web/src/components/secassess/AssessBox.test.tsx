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
import { BOX_FORM_EMPTY, boxPlanPath, type AssessBoxRun, type BoxForm, type BoxPlan, type BoxStep } from "@/lib/secAssessBox";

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
      step("sca", "Dependencies", { phase: 5, selected: false, skip: "not_in_box", skip_why: "Dependencies does not run in a box in this version." }),
      step("iac", "Infrastructure code", { phase: 5, skip: "not_in_box", skip_why: "Infrastructure code does not run in a box in this version." }),
      step("secrets", "Secrets in files", { where: "daemon", selected: true, runs: true }),
      step("tests", "Tests", { where: "run_box", trust: "observed", phase: 2 }),
      step("dast", "App scan", { where: "run_box", trust: "observed", phase: 3 }),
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

test("the plan for a folder offers the scan steps and shows the two that do not run in a box yet as not offered", async () => {
  await seed(BOX_FORM_EMPTY, planAnswer(boxPlan()));
  const html = dialog(BOX_FORM_EMPTY);
  assert.match(html, /data-testid="assess-box-plan"/);
  assert.match(html, /data-testid="assess-box-source-folder"/);
  // The default steps are ticked; Dependencies and Infrastructure code are present but cannot be ticked.
  assert.match(html, /<input[^>]*checked=""[^>]*data-testid="assess-box-step-sast"|<input[^>]*data-testid="assess-box-step-sast"[^>]*checked=""/);
  assert.match(html, /<input[^>]*disabled=""[^>]*data-testid="assess-box-step-sca"|<input[^>]*data-testid="assess-box-step-sca"[^>]*disabled=""/);
  assert.match(html, /<input[^>]*disabled=""[^>]*data-testid="assess-box-step-iac"|<input[^>]*data-testid="assess-box-step-iac"[^>]*disabled=""/);
  assert.match(html, /data-testid="assess-box-skip-sca"[^>]*>Dependencies does not run in a box in this version\./);
  assert.match(html, /data-testid="assess-box-skip-iac"/);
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
