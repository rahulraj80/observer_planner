import { test } from "node:test";
import assert from "node:assert/strict";
import {
  acceptsLegal,
  accountReq,
  accountText,
  canRegister,
  changeLine,
  keptLines,
  offerUndo,
  offerUse,
  useBody,
  useFootnote,
  useList,
  useRefusal,
  type SandholdAccount,
  type SandholdUseView,
} from "./sandholdUse.ts";

const fresh: SandholdUseView = {
  in_use: false,
  changes: [
    { setting: "components: terminals.sandbox.sandhold", label: "Turn on SandHold sandboxes (the component)", from: "off", to: "on" },
    { setting: "terminal.sandbox.backends", label: "Put SandHold first in the sandbox backends, so New Terminal starts on it", from: "[bwrap]", to: "[sandhold, bwrap]" },
  ],
  fingerprint: "fp-use",
  can_undo: false,
  undo: [],
};

test("a fresh install offers Use SandHold with its list, not the undo", () => {
  assert.equal(offerUse(fresh), true);
  assert.equal(offerUndo(fresh), false);
  assert.deepEqual(useList(fresh, "use"), { changes: fresh.changes, fingerprint: "fp-use" });
  assert.equal(changeLine(fresh.changes[1]), "Put SandHold first in the sandbox backends, so New Terminal starts on it: [bwrap] to [sandhold, bwrap]");
  assert.equal(useBody("fp-use"), '{"fingerprint":"fp-use"}');
});

test("in use: the undo with its own fingerprint, no Use", () => {
  const inUse: SandholdUseView = { in_use: true, changes: [], can_undo: true, undo: [fresh.changes[0]], undo_fingerprint: "fp-undo" };
  assert.equal(offerUse(inUse), false);
  assert.equal(offerUndo(inUse), true);
  assert.equal(useList(inUse, "undo").fingerprint, "fp-undo");
  // In use but set up by hand: nothing to undo.
  assert.equal(offerUndo({ ...inUse, can_undo: false, undo: [] }), false);
});

test("an organization that sets the backends: no button", () => {
  assert.equal(offerUse({ ...fresh, refused: "Your organization sets this machine's sandbox backends" }), false);
  assert.equal(offerUse(null), false);
});

test("a refusal reads the daemon's error and fix", () => {
  assert.deepEqual(useRefusal('{"error":"An AI agent asked","fix":"Press it yourself.","code":"agent_initiated"}'), {
    message: "An AI agent asked",
    fix: "Press it yourself.",
    code: "agent_initiated",
  });
  assert.deepEqual(useRefusal("forbidden: missing token\n"), { message: "forbidden: missing token" });
  assert.deepEqual(useRefusal(""), { message: "The change could not be made." });
});

const oneStep: SandholdAccount = {
  needed: true,
  node: "https://sandhold.superbased.app:48000",
  defaulted: true,
  one_step: true,
  open: true,
  terms: { version: "t1", url: "https://sandhold.superbased.app:48000/legal/terms" },
  dpa: { version: "d1", url: "https://sandhold.superbased.app:48000/legal/dpa" },
  lines: [
    "Creates a SandHold account for this machine on https://sandhold.superbased.app:48000.",
    "Start free with no card.",
    "Pressing it accepts SandHold's Terms (https://sandhold.superbased.app:48000/legal/terms) and DPA (https://sandhold.superbased.app:48000/legal/dpa).",
  ],
};

test("the org path: the click connects through the org, no account and no Terms", () => {
  const org: SandholdAccount = {
    needed: true,
    node: "https://sandhold.acme.example",
    one_step: false,
    open: false,
    terms: { version: "", url: "" },
    dpa: { version: "", url: "" },
    org: true,
    org_node_name: "Team box",
    lines: ["Connects this machine through your org to Team box (https://sandhold.acme.example): each call carries a short-lived token from your org. No SandHold account is made and no key is kept."],
  };
  assert.equal(canRegister(org), false);
  assert.equal(acceptsLegal(org), false);
  assert.deepEqual(accountReq(org), { node: org.node, terms: "", dpa: "", org: true });
  assert.equal(useFootnote("use", org), "Allowing an agent and a folder stays New Terminal's own step.");
  assert.deepEqual(accountText(org), org.lines);
});

test("the one-step sign-up: what the click sends about the account", () => {
  assert.equal(canRegister(oneStep), true);
  assert.deepEqual(accountReq(oneStep), { node: oneStep.node, terms: "t1", dpa: "d1" });
  assert.equal(useBody("fp", accountReq(oneStep)), JSON.stringify({ fingerprint: "fp", account: { node: oneStep.node, terms: "t1", dpa: "d1" } }));
  assert.equal(useBody("fp"), JSON.stringify({ fingerprint: "fp" }));
  // The Terms line is shown with links, not as text.
  assert.deepEqual(accountText(oneStep), oneStep.lines.slice(0, 2));
  // An older node: the browser sign-in next, no versions sent.
  const older = { ...oneStep, one_step: false, browser: true, terms: { version: "", url: "" }, dpa: { version: "", url: "" } };
  assert.equal(canRegister(older), false);
  assert.deepEqual(accountReq(older), { node: oneStep.node, terms: "", dpa: "" });
  // Closed to new accounts, connected, or unreachable: nothing sent.
  assert.equal(accountReq({ ...oneStep, open: false }), undefined);
  assert.equal(accountReq({ ...oneStep, needed: false }), undefined);
  assert.equal(accountReq({ ...oneStep, one_step: false, problem: "timeout" }), undefined);
  // A machine the node knows connects again even while sign-up is closed.
  assert.equal(canRegister({ ...oneStep, open: false, known: true }), true);
});

test("the footnote says nothing leaves the machine only when nothing does", () => {
  assert.match(useFootnote("use", null), /sends nothing off this machine/);
  assert.doesNotMatch(useFootnote("use", oneStep), /sends nothing off this machine/);
  assert.match(useFootnote("undo", oneStep), /changed again since/);
});

test("a terms_changed refusal carries the new account view", () => {
  const r = useRefusal(JSON.stringify({ error: "SandHold's Terms or DPA changed since they were shown.", fix: "Look again.", code: "terms_changed", account: { ...oneStep, terms: { version: "t2", url: "x" } } }));
  assert.equal(r.code, "terms_changed");
  assert.equal(r.account?.terms.version, "t2");
});

test("changed again since: no longer in use, but the rest can still be put back (S3)", () => {
  const partly: SandholdUseView = { ...fresh, can_undo: true, undo: [fresh.changes[0]], undo_fingerprint: "fp-undo" };
  assert.equal(offerUndo(partly), true);
});

test("the kept settings each say why", () => {
  const v: SandholdUseView = {
    ...fresh,
    kept: ["terminal.sandbox.default_on", "the SandHold component"],
    kept_why: { "the SandHold component": "your organization manages this machine's components, so it stays on" },
  };
  assert.deepEqual(keptLines(v), [
    "terminal.sandbox.default_on",
    "the SandHold component (your organization manages this machine's components, so it stays on)",
  ]);
  assert.deepEqual(keptLines(fresh), []);
});
