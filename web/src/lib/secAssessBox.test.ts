// Tests of the box assessment's pure model (W2): the plan's address, the launch
// body, the closed words of a step's status, and the helpers the plan dialog reads.
// Run by `npm test` (node's strip-types runner, no DOM).

import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { HELP_REGISTRY } from "./help.ts";
import { clearanceRegExp, parseClearanceList } from "./secAssessBanned.ts";
import {
  BOX_DEFAULT_STEPS,
  BOX_FORM_EMPTY,
  BOX_KIND,
  boxFetchWords,
  boxGoneWords,
  boxHeld,
  boxLaunchBody,
  boxMissingProfiles,
  boxPlanPath,
  boxProfileOfferWords,
  boxRunLine,
  boxRunReachWords,
  boxRunsCode,
  boxSourceLine,
  boxStatusLabel,
  boxStatusTone,
  boxStepNotInBox,
  type AssessBoxRun,
  type BoxForm,
  type BoxPlan,
  type BoxProfile,
} from "./secAssessBox.ts";

const profile = (name: string, exists: boolean, hosts?: string[]): BoxProfile => ({ name, exists, hosts, words: `${name} words` });

function plan(over: Partial<BoxPlan> = {}): BoxPlan {
  return {
    available: true,
    connected: true,
    request: {},
    steps: [],
    scan: profile("assess-scan", true),
    run: profile("assess-run", true),
    fetch: profile("assess-fetch", true, ["github.com", "gitlab.com"]),
    can_offer_profiles: true,
    sealed_offered: true,
    upload: { files: 3, bytes: 900, excluded: 0 },
    minutes: 15,
    daily_minutes: 240,
    used_minutes: 0,
    scan_box: true,
    run_box: false,
    fetch_box: false,
    tier: "Vault",
    measures: [],
    remote_clone_allowed: true,
    ...over,
  };
}

test("the default steps are the static scan and the secrets step: dependencies and infrastructure code do not run in a box yet", () => {
  assert.deepEqual([...BOX_DEFAULT_STEPS], ["sast", "secrets"]);
  assert.deepEqual(BOX_FORM_EMPTY.steps, ["sast", "secrets"]);
  assert.equal(BOX_FORM_EMPTY.source, "folder");
  assert.equal(boxStepNotInBox({ phase: 5 }), true);
  assert.equal(boxStepNotInBox({ phase: 3 }), false);
});

test("the plan's address carries only what a chosen step uses", () => {
  const url = new URL(boxPlanPath("/api/security/assessments/plan", "h1", BOX_FORM_EMPTY, "n1"), "http://x");
  assert.equal(url.searchParams.get("kind"), BOX_KIND);
  assert.equal(url.searchParams.get("project"), "h1");
  assert.equal(url.searchParams.get("steps"), "sast,secrets");
  for (const k of ["test_command", "app_start", "app_port", "run_confirm", "dast_accept", "repo_url", "commit", "sealed"]) assert.equal(url.searchParams.has(k), false, k);
  const full: BoxForm = {
    ...BOX_FORM_EMPTY,
    steps: ["sast", "tests", "dast"],
    sealed: true,
    testCommand: " make test ",
    appStart: "python3 app.py",
    appPort: "5000",
    appPath: "/",
    runConfirm: true,
    dastAccept: true,
  };
  const q = new URL(boxPlanPath("/p", "h1", full, "n2"), "http://x").searchParams;
  assert.equal(q.get("test_command"), "make test");
  assert.equal(q.get("app_start"), "python3 app.py");
  assert.equal(q.get("app_port"), "5000");
  assert.equal(q.get("run_confirm"), "1");
  assert.equal(q.get("dast_accept"), "1");
  assert.equal(q.get("sealed"), "1");
  // An app scan field is not sent when the step is not chosen, and a tick needs a step that runs code.
  const noDast = new URL(boxPlanPath("/p", "h1", { ...full, steps: ["sast"] }, "n3"), "http://x").searchParams;
  for (const k of ["test_command", "app_start", "run_confirm", "dast_accept"]) assert.equal(noDast.has(k), false, k);
});

test("a repository goes in the address and the body only when the source is a repository", () => {
  const typed: BoxForm = { ...BOX_FORM_EMPTY, repoUrl: " https://github.com/acme/app ", commit: "a".repeat(40) };
  const folder = new URL(boxPlanPath("/p", "h1", typed, "n"), "http://x").searchParams;
  assert.equal(folder.has("repo_url"), false);
  assert.equal(folder.has("commit"), false);
  const repo = new URL(boxPlanPath("/p", "h1", { ...typed, source: "repo" }, "n"), "http://x").searchParams;
  assert.equal(repo.get("repo_url"), "https://github.com/acme/app");
  assert.equal(repo.get("commit"), "a".repeat(40));
  const body = boxLaunchBody("h1", "run1", { ...typed, source: "repo" }, "scope-1") as { box: Record<string, unknown> };
  assert.equal(body.box.repo_url, "https://github.com/acme/app");
  assert.equal(body.box.commit, "a".repeat(40));
  const bodyFolder = boxLaunchBody("h1", "run1", typed, "scope-1") as { box: Record<string, unknown> };
  assert.equal("repo_url" in bodyFolder.box, false);
  assert.equal("commit" in bodyFolder.box, false);
});

test("the launch body is confirmed by the scope key and carries the ticks only for steps that run code", () => {
  const form: BoxForm = { ...BOX_FORM_EMPTY, steps: ["sast", "dast"], appStart: "node app.js", appPort: "3000", runConfirm: true, dastAccept: true };
  assert.deepEqual(boxLaunchBody("h1", "r1", form, "scope-9"), {
    assessment: BOX_KIND,
    project_root_hash: "h1",
    run_id: "r1",
    box: { steps: ["sast", "dast"], confirm: "scope-9", app_start: "node app.js", app_port: 3000, run_confirm: true, dast_accept: true },
  });
  const scanOnly = boxLaunchBody("h1", "r1", { ...form, steps: ["sast"] }, "k") as { box: Record<string, unknown> };
  assert.deepEqual(scanOnly.box, { steps: ["sast"], confirm: "k" });
  assert.equal(boxRunsCode(["sast"]), false);
  assert.equal(boxRunsCode(["sast", "tests"]), true);
});

test("a held launch is recognised by its code", () => {
  assert.equal(boxHeld({ code: "confirm_required" }), true);
  assert.equal(boxHeld({ code: "other" }), false);
  assert.equal(boxHeld(null), false);
  assert.equal(boxHeld("confirm_required"), false);
});

test("the profiles the plan asks to create are the ones its boxes use", () => {
  const all = plan({ scan: profile("assess-scan", false), run: profile("assess-run", false), fetch: profile("assess-fetch", false) });
  assert.deepEqual(boxMissingProfiles(all, BOX_FORM_EMPTY).map((p) => p.name), ["assess-scan", "assess-run"]);
  assert.deepEqual(boxMissingProfiles(all, { ...BOX_FORM_EMPTY, source: "repo" }).map((p) => p.name), ["assess-scan", "assess-run", "assess-fetch"]);
  assert.deepEqual(boxMissingProfiles(plan(), { ...BOX_FORM_EMPTY, source: "repo" }), []);
});

test("the fetch sentence names the hosts the fetch box reaches and says no repository code runs there", () => {
  const w = boxFetchWords(plan());
  assert.match(w, /reaches only github\.com, gitlab\.com/);
  assert.match(w, /None of the repository's code runs in the fetch box/);
  assert.match(boxFetchWords(plan({ fetch: profile("assess-fetch", false) })), /only the git hosts you listed/);
});

test("a step has no word that says clean, passed or verified", () => {
  for (const s of ["found", "none_reported", "unknown", "not_run", "observed"]) {
    const w = boxStatusLabel(s);
    assert.doesNotMatch(w, /clean|pass|verified|safe|secure/i, s);
  }
  assert.equal(boxStatusLabel("none_reported"), "None reported");
  assert.equal(boxStatusLabel("observed"), "Observed");
  assert.equal(boxStatusTone("none_reported"), "info");
  assert.equal(boxStatusTone("found"), "warn");
  assert.equal(boxStatusTone("unknown"), "warn");
  assert.equal(boxStatusTone("observed"), "neutral");
});

function run(over: Partial<AssessBoxRun> = {}): AssessBoxRun {
  return {
    phase: "ended",
    planned: ["sast", "secrets"],
    done: 2,
    live: false,
    source: "folder",
    tier: "Vault",
    files: 3,
    bytes: 900,
    excluded: 0,
    results: [],
    boxes_gone: true,
    started_at: "2026-12-03T00:00:00Z",
    ...over,
  };
}

test("a run's line counts findings and the steps that did not count", () => {
  assert.equal(
    boxRunLine(
      run({
        results: [
          { step: "sast", status: "found", words: "w", findings: 2 },
          { step: "secrets", status: "not_run", words: "w", findings: 0 },
        ],
      }),
    ),
    "2 steps, 2 findings, 1 not counted",
  );
  assert.equal(boxRunLine(run({ live: true, current: "sast", done: 0 })), "Running sast (0 of 2 steps done)");
  assert.match(boxGoneWords(run()), /Every box this run made was deleted/);
  assert.match(boxGoneWords(run({ boxes_gone: false })), /not confirmed deleted/);
  assert.equal(boxGoneWords(run({ live: true })), "");
});

test("a run names where its files came from", () => {
  assert.equal(boxSourceLine(run()), "Files from the project's folder.");
  assert.equal(boxSourceLine(run({ source: "repository", repo: "https://github.com/acme/app", commit: "a".repeat(40) })), `Files from https://github.com/acme/app at commit ${"a".repeat(12)}.`);
  assert.equal(boxSourceLine(run({ source: "repository" })), "Files from a repository.");
});

test("the box card's help entry exists, is related to the assessments entries and reads as no clearance", () => {
  const banned = clearanceRegExp(parseClearanceList(readFileSync(new URL("../../../internal/secassess/testdata/clearance_words.json", import.meta.url), "utf8")));
  const entry = HELP_REGISTRY.find((e) => e.id === "card.code_security_assess_box");
  assert.ok(entry, "the card's help id has no entry");
  assert.ok((entry.related ?? []).includes("card.code_security_assess"));
  for (const id of entry.related ?? []) assert.ok(HELP_REGISTRY.some((e) => e.id === id), `${id} is not an entry`);
  for (const s of [entry.title, entry.oneLiner, entry.detail ?? ""]) assert.doesNotMatch(s, banned, s.slice(0, 80));
  // It says the honest things: dependencies do not run, a profile with a secret is refused, repository needs the switch.
  assert.match(entry.detail ?? "", /do not run in a box in this version/);
  assert.match(entry.detail ?? "", /links a secret is refused/);
  assert.match(entry.detail ?? "", /Allow remote clone/);
});

test("the run box's reach is the network its profile derives, said plainly", () => {
  const withHosts = (hosts: string[], network = "limited") => plan({ run: { name: "assess-run", exists: true, network, hosts, words: "w" } });
  assert.equal(boxRunReachWords(withHosts(["pypi.org", "registry.npmjs.org"])), "The run box reaches only pypi.org, registry.npmjs.org.");
  assert.equal(boxRunReachWords(withHosts([], "none")), "The run box reaches no host.");
  assert.match(boxRunReachWords(withHosts([], "open")), /whole internet/);
});

test("the profile offer says what was made, what was there, what could not be made, and which hosts the organization's list left out", () => {
  const banned = clearanceRegExp(parseClearanceList(readFileSync(new URL("../../../internal/secassess/testdata/clearance_words.json", import.meta.url), "utf8")));
  const words = boxProfileOfferWords([
    { name: "assess-scan", existed: true },
    { name: "assess-run", created: true, left: ["proxy.golang.org", "sum.golang.org"] },
    { name: "assess-fetch", problem: "The node refused." },
    { name: "assess-extra", created: true },
  ]);
  assert.match(words, /assess-scan: was already there\./);
  assert.match(words, /assess-run: created without proxy\.golang\.org, sum\.golang\.org, which your organization's network list does not allow\./);
  assert.match(words, /assess-fetch: The node refused\./);
  assert.match(words, /assess-extra: created\./);
  assert.doesNotMatch(words, banned);
  assert.equal(boxProfileOfferWords(undefined), "");
});
