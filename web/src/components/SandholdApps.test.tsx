// Render tests of the Apps section on Terminals > Sandboxes
// (components/SandholdApps.tsx) and its pure helpers (lib/sdkApps.ts).

import { test } from "node:test";
import assert from "node:assert/strict";
import { renderToStaticMarkup } from "react-dom/server";
import { SandholdAppsView } from "@/components/SandholdApps";
import { actionRequest, actionsFor, dataLeavesNote, type SdkApp, type SdkAppsReply } from "@/lib/sdkApps";

const app = (over: Partial<SdkApp>): SdkApp => ({
  id: "app_1",
  name: "bot",
  scopes: ["sdk:sandbox"],
  status: "pending",
  requested_at: "2026-12-02T10:00:00Z",
  quota: { boxes_at_once: 2, runs_per_minute: 30, box_minutes_per_day: 60 },
  profiles_allowed: [],
  asks: [],
  open_boxes: 0,
  box_minutes_today: 0,
  consent_needed: false,
  ...over,
});
const reply = (apps: SdkApp[], over: Partial<SdkAppsReply> = {}): SdkAppsReply => ({
  apps,
  via: "key",
  node: "https://sandhold.example",
  connection_problem: "",
  confirm_token: "ct",
  data_leaves: true,
  ...over,
});

test("buttons follow the app's state", () => {
  assert.deepEqual(actionsFor(app({}), true), ["approve", "deny"]);
  assert.deepEqual(actionsFor(app({ status: "approved" }), true), ["revoke"]);
  assert.deepEqual(actionsFor(app({ status: "approved", consent_needed: true }), true), ["consent", "revoke"]);
  assert.deepEqual(actionsFor(app({ status: "approved", consent_needed: true }), false), ["revoke"]);
  assert.deepEqual(actionsFor(app({ status: "revoked" }), true), ["remove"]);
});

test("each action is the route the node serves", () => {
  assert.deepEqual(actionRequest(app({}), "approve"), { method: "POST", path: "/api/sdk/apps/app_1/approve", body: "{}" });
  assert.deepEqual(actionRequest(app({}), "allow", "py-data"), { method: "POST", path: "/api/sdk/apps/app_1/allow", body: '{"profile":"py-data"}' });
  assert.deepEqual(actionRequest(app({}), "remove"), { method: "DELETE", path: "/api/sdk/apps/app_1" });
});

test("the note says where files go", () => {
  assert.match(dataLeavesNote(reply([])), /files and output go to that node/);
  assert.match(dataLeavesNote(reply([], { via: "org", data_leaves: false })), /organization's compute/);
  assert.match(dataLeavesNote(reply([], { connection_problem: "not connected" })), /cannot be reached: not connected/);
});

test("a pending app shows Approve and Deny; an ask shows Allow", () => {
  const html = renderToStaticMarkup(
    <SandholdAppsView reply={reply([app({}), app({ id: "app_2", name: "bot2", status: "approved", asks: ["(default)"] })])} busy={false} err="" onAct={() => {}} />,
  );
  assert.match(html, />Approve</);
  assert.match(html, />Deny</);
  assert.match(html, /run code on the default profile for the first time/);
  assert.match(html, />Allow</);
  assert.doesNotMatch(html, /sbat1_/);
});

test("no app yet says how one asks", () => {
  const html = renderToStaticMarkup(<SandholdAppsView reply={reply([])} busy={false} err="" onAct={() => {}} />);
  assert.match(html, /No app has asked yet/);
});
