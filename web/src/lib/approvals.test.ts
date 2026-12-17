import { test } from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import {
  ACTION_LABELS,
  AGENT_BROWSER_BANNER,
  approveCommand,
  approveLabel,
  heldRequestId,
  matchesItem,
  resultLines,
  tabFrom,
  untilText,
} from "./approvals.ts";

test("tabFrom: an unknown or missing tab is Waiting", () => {
  assert.equal(tabFrom(null), "waiting");
  assert.equal(tabFrom("bogus"), "waiting");
  assert.equal(tabFrom("exceptions"), "exceptions");
  assert.equal(tabFrom("history"), "history");
});

test("approve labels and the terminal twin name the span", () => {
  assert.equal(approveLabel("once"), "Approve once");
  assert.equal(approveLabel("1h"), "Approve for 1 h");
  assert.equal(approveLabel("7d"), "Approve for 7 days");
  assert.equal(approveLabel("project"), "Approve for this project");
  assert.equal(approveLabel("always"), "Approve always");
  assert.equal(approveCommand({ short: "h-3f2a9c11" }, "once"), "observer approvals approve h-3f2a9c11");
  assert.equal(approveCommand({ short: "h-3f2a9c11" }, "8h"), "observer approvals approve h-3f2a9c11 --for 8h");
});

test("matchesItem: the whole id or a prefix of at least 6 digits", () => {
  const id = "h-3f2a9c11aabbccdd";
  assert.equal(matchesItem(id, id), true);
  assert.equal(matchesItem(id, "h-3f2a9c"), true);
  assert.equal(matchesItem(id, "H-3F2A9C"), true);
  assert.equal(matchesItem(id, "h-3f2a9"), false);
  assert.equal(matchesItem(id, null), false);
  assert.equal(matchesItem(id, "h-ffffff"), false);
});

test("resultLines: the sign-in page and code of an approved connect, http(s) links only", () => {
  const lines = resultLines({ status: 202, body: { state: "waiting", page: "https://node.example/device", user_code: "ABCD-1234" } });
  assert.deepEqual(lines, [
    { label: "Approve this machine on the node's page", href: "https://node.example/device" },
    { label: "The page must show this code", text: "ABCD-1234" },
  ]);
  assert.deepEqual(resultLines({ status: 200, body: { url: "javascript:alert(1)" } }), [{ label: "Done", text: "It ran as it was asked." }]);
  assert.deepEqual(resultLines({ status: 200, body: { message: ["Connected.", "Node n."] } }), [{ label: "Said", text: "Connected. Node n." }]);
  const failed = resultLines({ status: 409, body: { error: "A sign-in is already running.", fix: "Finish it." } });
  assert.equal(failed[0].label, "It failed when it ran");
  assert.equal(failed[1].text, "Finish it.");
  assert.deepEqual(resultLines(undefined), []);
});

test("untilText: removed, until removed, or a time", () => {
  assert.equal(untilText({ removed_at: "2026-12-16T10:00:00Z", active: false }), "Removed");
  assert.equal(untilText({ active: true }), "Until you remove it");
  assert.match(untilText({ until: "2026-12-16T11:00:00Z", active: true }), /^Until /);
  assert.match(untilText({ until: "2026-12-16T11:00:00Z", active: false }), /^Ended /);
});

test("heldRequestId reads a 202 approval_required answer only", () => {
  assert.equal(heldRequestId('{"code":"approval_required","request_id":"h-1"}'), "h-1");
  assert.equal(heldRequestId('{"code":"agent_initiated"}'), "");
  assert.equal(heldRequestId("not json"), "");
});

test("the page's buttons use the vocabulary and the banner words", () => {
  const page = readFileSync(new URL("../pages/Approvals.tsx", import.meta.url), "utf8");
  assert.ok(page.includes("AGENT_BROWSER_BANNER"));
  assert.equal(AGENT_BROWSER_BANNER, "This browser was opened by an AI agent, so it can look but not decide.");
  for (const label of ["reject", "dismiss", "remove", "open"] as const) {
    assert.ok(page.includes(`ACTION_LABELS.${label}`), `the page shows ${ACTION_LABELS[label]}`);
  }
});
