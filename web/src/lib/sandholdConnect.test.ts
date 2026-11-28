import { test } from "node:test";
import assert from "node:assert/strict";
import { connectBody, flowFromError, flowRow, FLOW_ROWS, minutesLeft, nodeAddressProblem } from "./sandholdConnect.ts";

test("every state the daemon names has one row", () => {
  const daemon = ["idle", "starting", "waiting", "connected", "denied", "expired", "cancelled", "no_sign_in", "failed"];
  assert.deepEqual(
    FLOW_ROWS.map((r) => r.state),
    daemon,
  );
  for (const s of ["starting", "waiting"]) assert.equal(flowRow(s).running, true, s);
  for (const s of ["connected", "denied", "expired", "cancelled", "no_sign_in", "failed"]) assert.equal(flowRow(s).running, false, s);
  assert.equal(flowRow("waiting").showCode, true);
  assert.equal(flowRow("something new").state, "failed");
  assert.equal(flowRow(undefined).state, "idle");
});

test("connect bodies and node addresses", () => {
  assert.equal(connectBody(""), "{}");
  assert.equal(connectBody("  https://n.example "), '{"node":"https://n.example"}');
  assert.equal(nodeAddressProblem(""), "");
  assert.equal(nodeAddressProblem("https://n.example"), "");
  assert.match(nodeAddressProblem("n.example"), /https:\/\//);
});

test("minutes left on the code", () => {
  const now = Date.parse("2026-11-28T12:00:00Z");
  assert.equal(minutesLeft("2026-11-28T12:10:00Z", now), 10);
  assert.equal(minutesLeft("2026-11-28T11:00:00Z", now), 0);
  assert.equal(minutesLeft(undefined, now), 0);
});

test("a refusal's body: the agent refusal, a sign-in already running, plain text", () => {
  const agent = flowFromError(JSON.stringify({ error: "An AI agent asked to connect this machine to SandHold. Only a person connects it.", fix: "Press Connect on Terminals > Sandboxes yourself.", code: "agent_initiated" }));
  assert.equal(agent.code, "agent_initiated");
  assert.equal(agent.flow, null);
  const running = flowFromError(JSON.stringify({ error: "a SandHold sign-in is already running", connect: { state: "waiting", user_code: "A" } }));
  assert.equal(running.flow?.state, "waiting");
  const ended = flowFromError(JSON.stringify({ state: "no_sign_in", message: "This node has no browser sign-in.", fix: "Ask the node's operator." }));
  assert.equal(ended.flow?.state, "no_sign_in");
  assert.equal(ended.error, "This node has no browser sign-in.");
  assert.equal(flowFromError("forbidden").error, "forbidden");
});
