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
  BOX_EXTRA_HOSTS,
  BOX_EXTRA_HOST_WHY,
  BOX_FORM_EMPTY,
  BOX_KIND,
  boxExtraHostsNote,
  boxExtraHostsWords,
  boxFetchWords,
  boxFilesLine,
  boxGoneWords,
  boxHeld,
  boxLaunchBody,
  boxMissingProfiles,
  boxPlanPath,
  boxProfileOfferWords,
  boxReachedHosts,
  boxReviewChoices,
  boxReviewModelParam,
  boxReviewProfileOffer,
  boxReviewWaiting,
  boxReviews,
  boxRunLine,
  boxRunReachWords,
  boxRunsCode,
  boxSourceLine,
  boxStatusLabel,
  boxStepFilesWords,
  boxStatusTone,
  type AssessBoxRun,
  type BoxForm,
  type BoxPlan,
  type BoxProfile,
  type BoxReviewProvider,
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
    review_box: false,
    review: { words: "", providers: [], limits: [] },
    tier: "Vault",
    measures: [],
    remote_clone_allowed: true,
    ...over,
  };
}

const nvidia = (over: Partial<BoxReviewProvider> = {}): BoxReviewProvider => ({
  id: "nvidia",
  title: "NVIDIA API catalog",
  host: "integrate.api.nvidia.com",
  secret: "NVIDIA_API_KEY",
  models: [{ id: "nvidia/nemotron-3.5-lightning-30b-a3b", label: "Nemotron 3.5 Lightning" }],
  key: "ready",
  key_words: "The key NVIDIA_API_KEY is bound to integrate.api.nvidia.com.",
  profile: profile("assess-review-nvidia", true),
  can_offer_profile: false,
  ...over,
});
const zenFree = (): BoxReviewProvider => ({ id: "zen-free", title: "OpenCode Zen free models", host: "opencode.ai", free: true, models: [], key: "unsupported", key_words: "w", profile: profile("assess-review-zen-free", false), can_offer_profile: false });
const reviewForm: BoxForm = { ...BOX_FORM_EMPTY, steps: ["sast", "review"], reviewProvider: "nvidia", reviewModel: " nvidia/x " };

test("the default steps are the static scan and the secrets step: dependencies and infrastructure code are offered, ticked by the person", () => {
  assert.deepEqual([...BOX_DEFAULT_STEPS], ["sast", "secrets"]);
  assert.deepEqual(BOX_FORM_EMPTY.steps, ["sast", "secrets"]);
  assert.equal(BOX_FORM_EMPTY.source, "folder");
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
  // An extra host is named only when the plan allows it for this run (a GitLab repository).
  assert.match(boxFetchWords(plan()), /reaches only github\.com, brings/);
  const gitlab = { host: "gitlab.com", box: "fetch", group: "gitlab", why: "to fetch your repository from GitLab" };
  const w = boxFetchWords(plan({ extra_hosts: { on: true, allowed: [gitlab], words: "Allowed: gitlab.com (to fetch your repository from GitLab)." } }));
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
  // It says the honest things: what the two steps send and that the box fetches nothing, a profile with a secret is refused, repository needs the switch.
  assert.match(entry.detail ?? "", /Dependencies \(osv-scanner\) and Infrastructure code \(Trivy\)/);
  assert.match(entry.detail ?? "", /The box has no network and fetches nothing/);
  assert.match(entry.detail ?? "", /links a secret is refused/);
  assert.match(entry.detail ?? "", /Allow remote clone/);
});

test("the run box's reach is the network its profile derives, said plainly", () => {
  const withHosts = (hosts: string[], network = "limited") => plan({ run: { name: "assess-run", exists: true, network, hosts, words: "w" } });
  assert.equal(boxRunReachWords(withHosts(["pypi.org", "registry.npmjs.org"])), "The run box reaches only pypi.org, registry.npmjs.org.");
  assert.equal(boxRunReachWords(withHosts([], "none")), "The run box reaches no host.");
  assert.match(boxRunReachWords(withHosts([], "open")), /whole internet/);
});

test("the extra hosts: the plan's words, the choice in the plan's address and the launch body, the hosts a box reaches", () => {
  const go = (box: string) => ({ host: box === "run" ? "proxy.golang.org" : "gitlab.com", box, group: "go", why: "Go modules for your tests" });
  const p = plan({
    run: { name: "assess-run", exists: true, network: "limited", hosts: ["deb.debian.org", "proxy.golang.org", "sum.golang.org"], words: "w" },
    extra_hosts: { on: true, allowed: [go("run")], words: "Allowed: proxy.golang.org (Go modules for your tests)." },
  });
  assert.equal(boxExtraHostsWords(p), "Allowed: proxy.golang.org (Go modules for your tests).");
  assert.deepEqual(boxReachedHosts(p, "run", p.run.hosts), ["deb.debian.org", "proxy.golang.org"]);
  assert.equal(boxRunReachWords(p), "The run box reaches only deb.debian.org, proxy.golang.org.");
  // Off: the box reaches only its strict list.
  const off = plan({ run: p.run, extra_hosts: { on: false, allowed: [], words: "Extra hosts are switched off for this run." } });
  assert.equal(boxRunReachWords(off), "The run box reaches only deb.debian.org.");
  const form: BoxForm = { ...BOX_FORM_EMPTY, noExtraHosts: true };
  assert.equal(new URL(boxPlanPath("/p", "h", form, "n"), "http://x").searchParams.get("no_extra_hosts"), "1");
  assert.equal(new URL(boxPlanPath("/p", "h", BOX_FORM_EMPTY, "n"), "http://x").searchParams.get("no_extra_hosts"), null);
  assert.equal((boxLaunchBody("h", "r", form, "k").box as { no_extra_hosts?: boolean }).no_extra_hosts, true);
  assert.equal("no_extra_hosts" in (boxLaunchBody("h", "r", BOX_FORM_EMPTY, "k").box as object), false);
});

test("the profile editor's note names each extra host with why, and how to switch them off", () => {
  assert.equal(boxExtraHostsNote(["deb.debian.org", "pypi.org"]), "");
  const n = boxExtraHostsNote(["deb.debian.org", "Proxy.golang.org", "sum.golang.org", "gitlab.com"]);
  assert.match(n, /^Allowed: proxy\.golang\.org, sum\.golang\.org \(Go modules for your tests\); gitlab\.com \(to fetch your repository from GitLab\)\./);
  assert.match(n, /switch them off for one run in its plan, or for every run in Settings, Code security/);
  // The list and the reasons are the Go core's (internal/secassess/box_hosts.go).
  const src = readFileSync(new URL("../../../internal/secassess/box_hosts.go", import.meta.url), "utf8");
  for (const h of BOX_EXTRA_HOSTS) assert.ok(src.includes(`Host: "${h}"`) && src.includes(`Why: "${BOX_EXTRA_HOST_WHY[h]}"`), h);
});

test("the profile offer says which extra hosts it added to a profile that was already there", () => {
  const w = boxProfileOfferWords([
    { name: "assess-run", existed: true, updated: true, added: ["proxy.golang.org", "sum.golang.org"] },
    { name: "assess-fetch", existed: true, updated: true, added: ["gitlab.com"], left: ["bitbucket.org"] },
    { name: "assess-scan", existed: true },
  ]);
  assert.match(w, /assess-run: was already there; added proxy\.golang\.org, sum\.golang\.org\. A run uses each only where it applies, and you can switch them off\./);
  assert.match(w, /assess-fetch: was already there; added gitlab\.com\..*Left out bitbucket\.org/);
  assert.match(w, /assess-scan: was already there\./);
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

test("the model review is in the address and the launch body only when its step is chosen, and the tick is sent as typed", () => {
  const off = new URL(boxPlanPath("/p", "h1", { ...reviewForm, steps: ["sast"], reviewConfirm: true }, "n"), "http://x");
  for (const k of ["review_model", "review_confirm"]) assert.equal(off.searchParams.has(k), false, k);
  assert.equal("review_model" in (boxLaunchBody("h1", "r", { ...reviewForm, steps: ["sast"], reviewConfirm: true }, "k").box as object), false);
  const on = new URL(boxPlanPath("/p", "h1", reviewForm, "n"), "http://x");
  assert.equal(on.searchParams.get("steps"), "sast,review");
  assert.equal(on.searchParams.get("review_model"), "nvidia:nvidia/x");
  assert.equal(on.searchParams.has("review_confirm"), false);
  const ticked = { ...reviewForm, reviewConfirm: true };
  assert.equal(new URL(boxPlanPath("/p", "h1", ticked, "n"), "http://x").searchParams.get("review_confirm"), "1");
  const body = boxLaunchBody("h1", "r", ticked, "scope") as { box: Record<string, unknown> };
  assert.equal(body.box.review_model, "nvidia:nvidia/x");
  assert.equal(body.box.review_confirm, true);
  assert.equal(body.box.confirm, "scope");
  // No model typed yet: nothing is sent for it.
  assert.equal(boxReviewModelParam({ reviewProvider: "nvidia", reviewModel: "  " }), "");
  assert.equal(boxReviewModelParam({ reviewProvider: "", reviewModel: "x" }), "");
  assert.equal(boxReviews(reviewForm), true);
  assert.equal(boxReviews(BOX_FORM_EMPTY), false);
  assert.equal(BOX_FORM_EMPTY.reviewConfirm, false);
  assert.deepEqual([...BOX_DEFAULT_STEPS], ["sast", "secrets"]);
});

test("the review asks for a provider, a model and the tick before it can start, and offers the profile only when the key is ready", () => {
  const box = plan({ review: { words: "w", providers: [nvidia({ can_offer_profile: true, profile: profile("assess-review-nvidia", false) }), zenFree()], limits: [] } });
  assert.equal(boxReviewWaiting(box, BOX_FORM_EMPTY), "");
  assert.match(boxReviewWaiting(box, { ...reviewForm, reviewProvider: "" }), /Pick the provider/);
  assert.match(boxReviewWaiting(box, { ...reviewForm, reviewModel: " " }), /Pick or type the model/);
  assert.equal(boxReviewWaiting(box, reviewForm), "Tick that the selected files go to integrate.api.nvidia.com.");
  assert.equal(boxReviewWaiting(box, { ...reviewForm, reviewConfirm: true }), "");
  assert.deepEqual(boxReviewChoices(box).map((p) => p.id), ["nvidia"]);
  assert.equal(boxReviewProfileOffer(box, reviewForm)?.id, "nvidia");
  assert.equal(boxReviewProfileOffer(box, BOX_FORM_EMPTY), undefined);
  const missingKey = plan({ review: { words: "w", providers: [nvidia({ key: "missing", can_offer_profile: false })], limits: [] } });
  assert.equal(boxReviewProfileOffer(missingKey, reviewForm), undefined);
});

test("a model review reads as the model's opinion: its own label, its comments are not findings", () => {
  assert.equal(boxStatusLabel("reviewed"), "Model review");
  assert.equal(boxStatusTone("reviewed"), "info");
  assert.equal(
    boxRunLine(
      run({
        results: [
          { step: "sast", status: "found", words: "w", findings: 2 },
          { step: "review", status: "reviewed", words: "3 model comments (not scanner findings)", findings: 0, comments: 3, model: "nvidia/x" },
        ],
      }),
    ),
    "2 steps, 2 findings, 3 model comments, not findings",
  );
  assert.equal(boxRunLine(run({ results: [{ step: "review", status: "reviewed", words: "w", findings: 0, comments: 1 }] })), "1 step, 1 model comment, not findings");
  // A review that did not answer counts among the steps that did not count.
  assert.equal(boxRunLine(run({ results: [{ step: "review", status: "unknown", words: "w", findings: 0 }] })), "1 step, 1 not counted");
});

test("the review's words read as no clearance", () => {
  const banned = clearanceRegExp(parseClearanceList(readFileSync(new URL("../../../internal/secassess/testdata/clearance_words.json", import.meta.url), "utf8")));
  for (const w of [boxStatusLabel("reviewed"), boxRunLine(run({ results: [{ step: "review", status: "reviewed", words: "w", findings: 0, comments: 2 }] }))]) {
    assert.doesNotMatch(w, banned, w);
  }
});

test("the review block's members are the ones the Go plan sends: every json key of those structs is read by the page's types", () => {
  const go = readFileSync(new URL("../../../internal/intelligence/dashboard/security_assess_box.go", import.meta.url), "utf8");
  const ts = readFileSync(new URL("./secAssessBox.ts", import.meta.url), "utf8");
  for (const struct of ["securityAssessBoxReviewJS", "securityAssessBoxProviderJS", "securityAssessBoxModelJS"]) {
    const m = go.match(new RegExp(`type ${struct} struct \\{([\\s\\S]*?)\\n\\}`));
    assert.ok(m, `${struct} not found in the Go source`);
    const keys = [...m![1].matchAll(/`json:"([a-z_]+)[,"]/g)].map((x) => x[1]);
    assert.ok(keys.length >= 2, `${struct}: read no keys`);
    for (const k of keys) assert.match(ts, new RegExp(`\\b${k}\\??:`), `${struct}.${k} is not a member of the page's types`);
  }
  // The step row's review members and the request's two.
  for (const k of ["model", "comments", "cost_words"]) assert.match(go.match(/type securityAssessBoxStepRowJS struct \{([\s\S]*?)\n\}/)![1], new RegExp(`json:"${k}[,"]`));
  for (const k of ["review_model", "review_confirm"]) assert.match(readFileSync(new URL("../../../internal/secassess/box.go", import.meta.url), "utf8"), new RegExp(`json:"${k}[,"]`));
});

// Q6c / Q6a: the files line and the host's words.
test("the files line says the upload when there was one, else the true count the scanners read and that none were copied", () => {
  const base = { live: false, files: 0, bytes: 0, excluded: 0 };
  assert.equal(boxFilesLine({ ...base, files: 3, bytes: 900, excluded: 1 }), "3 files (900 B) were copied, 1 kept out.");
  assert.equal(boxFilesLine({ ...base, scanned: 2179 }), "2179 files were read on this machine. None were copied.");
  assert.equal(boxFilesLine({ ...base, scanned: 1 }), "1 file was read on this machine. None were copied.");
  // Never "0 files were copied": a run that knows neither says nothing.
  assert.equal(boxFilesLine({ ...base }), "");
  assert.doesNotMatch(boxFilesLine({ ...base, scanned: 2179 }), /\b0 files\b/);
  assert.equal(boxFilesLine({ ...base, live: true, files: 3, scanned: 5 }), "");
});

test("a step says how many files it read, the review how many it showed the model", () => {
  assert.equal(boxStepFilesWords({ step: "sast", files: 120 }), "120 files read");
  assert.equal(boxStepFilesWords({ step: "secrets", files: 1 }), "1 file read");
  assert.equal(boxStepFilesWords({ step: "review", files: 40 }), "40 files shown to the model");
  assert.equal(boxStepFilesWords({ step: "review" }), "");
  assert.equal(boxStepFilesWords({ step: "sast", files: 0 }), "");
});

test("the step row's host_words, files and the run's scanned are members of the Go row the page reads", () => {
  const go = readFileSync(new URL("../../../internal/intelligence/dashboard/security_assess_box.go", import.meta.url), "utf8");
  const ts = readFileSync(new URL("./secAssessBox.ts", import.meta.url), "utf8");
  const row = go.match(/type securityAssessBoxStepRowJS struct \{([\s\S]*?)\n\}/)![1];
  for (const k of ["host_words", "files"]) {
    assert.match(row, new RegExp(`json:"${k}[,"]`));
    assert.match(ts, new RegExp(`\\b${k}\\??:`));
  }
  assert.match(go.match(/type securityAssessBoxJS struct \{([\s\S]*?)\n\}/)![1], /json:"scanned[,"]/);
  assert.match(ts, /\bscanned\??:/);
});
