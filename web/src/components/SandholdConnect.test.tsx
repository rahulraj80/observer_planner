// Render tests of the SandHold card's Connect and Disconnect buttons
// (components/SandholdConnect.tsx) and the card's org connection copy, one
// test per state the card shows.

import { test } from "node:test";
import assert from "node:assert/strict";
import { renderToStaticMarkup } from "react-dom/server";
import { SandholdConnect } from "@/components/SandholdConnect";
import { NodePlace, type SandholdPlace } from "@/components/SandboxesTab";

const consoleError = console.error;
console.error = (...args: unknown[]) => {
  if (typeof args[0] === "string" && args[0].includes("useLayoutEffect does nothing on the server")) return;
  consoleError(...args);
};

const none: SandholdPlace = {
  connected: false,
  offers: [],
  component_active: true,
  connect_command: "observer sandbox connect",
  confirm_token: "t",
  default_node: "https://sandhold.superbased.app:48000",
  offer:
    "Start free with no card: $10 of credit for 14 days on Sealed sandboxes. Pass a $1 card check (refunded at once) for a verified month: up to $80 of use in your first 30 days, Vault included. Press Connect to see this node's own offer.",
};

test("not connected: Connect, another node, and where it goes", () => {
  const html = renderToStaticMarkup(<SandholdConnect place={none} />);
  assert.match(html, />Connect</);
  assert.match(html, />Another node</);
  assert.match(html, /sandhold\.superbased\.app:48000/);
  assert.match(html, /create your account with an email, a password and a code from an authenticator app/);
  assert.doesNotMatch(html, /Connect through your org/);
  assert.doesNotMatch(html, />Disconnect</);
});

test("an enrolled org member: Connect through your org first, the individual path beside it", () => {
  const html = renderToStaticMarkup(
    <SandholdConnect place={{ ...none, org_connect: true, org_node: "https://sandhold.superbased.app:48000" }} />,
  );
  assert.match(html, /Connect through your org/);
  assert.match(html, /no sign-in page and no key kept/);
  assert.ok(html.indexOf("Connect through your org") < html.indexOf(">Connect<"));
});

test("waiting: the code, the approval page and Stop", () => {
  const html = renderToStaticMarkup(
    <SandholdConnect
      place={{
        ...none,
        connect: {
          state: "waiting",
          node: "https://sandhold.superbased.app:48000",
          user_code: "BCDF-GHJK",
          page: "https://sandhold.superbased.app:48000/app/#/device?code=BCDF-GHJK",
          same_node: true,
          open_page: true,
          offer: ["New to SandHold? Start free with no card: $10 of credit for 14 days on Sealed sandboxes."],
        },
      }}
    />,
  );
  assert.match(html, /data-connect-state="waiting"/);
  assert.match(html, /BCDF-GHJK<\/span>/);
  assert.match(html, /Open the approval page/);
  assert.match(html, /href="https:\/\/sandhold\.superbased\.app:48000\/app\/#\/device\?code=BCDF-GHJK"/);
  assert.match(html, /Start free with no card/, "the node's own offer is shown");
  assert.match(html, />Stop</);
  assert.doesNotMatch(html, /not under/);
});

test("waiting on a page off the node: a warning, never opened by itself", () => {
  const html = renderToStaticMarkup(
    <SandholdConnect
      place={{
        ...none,
        connect: { state: "waiting", node: "https://a.example", user_code: "X", page: "https://b.example/app", same_node: false },
      }}
    />,
  );
  assert.match(html, /it is not under https:\/\/a\.example: open it only if it is your node/);
});

test("connected with a key: Disconnect and another node", () => {
  const html = renderToStaticMarkup(
    <SandholdConnect place={{ ...none, connected: true, via: "key", node: "https://n.example" }} />,
  );
  assert.match(html, />Disconnect</);
  assert.match(html, /Connect another node/);
  assert.doesNotMatch(html, /Connect through your org/);
});

test("connected through SANDHOLD_API_KEY: nothing to disconnect here", () => {
  const html = renderToStaticMarkup(
    <SandholdConnect place={{ ...none, connected: true, via: "env", node: "https://n.example" }} />,
  );
  assert.doesNotMatch(html, />Disconnect</);
});

test("the card for an org connection says no key is kept", () => {
  const html = renderToStaticMarkup(
    <NodePlace
      place={{
        ...none,
        connected: true,
        via: "org",
        issuer: "https://localhost:8453",
        node: "https://sandhold.superbased.app:48000",
        user: "8711c6fb",
        org: "org_51003be097c140b3b1f2",
      }}
    />,
  );
  assert.match(html, /as a member of your Observer org/);
  assert.match(html, /No key is kept: each call carries a short-lived token from https:\/\/localhost:8453/);
  assert.doesNotMatch(html, /Key kept/);
  assert.doesNotMatch(html, /revokes the key/);
  assert.match(html, />Disconnect</);
});

test("not connected, the card shows the offer and Connect", () => {
  const html = renderToStaticMarkup(<NodePlace place={none} />);
  assert.match(html, /No node is connected/);
  assert.match(html, /Start free with no card/);
  assert.match(html, />Connect</);
});

test("not connected, the usual node takes the one-step sign-up: no page to open, the account and its Terms", () => {
  const html = renderToStaticMarkup(
    <SandholdConnect
      place={none}
      account={{
        needed: true,
        node: "https://sandhold.superbased.app:48000",
        one_step: true,
        open: true,
        terms: { version: "t1", url: "https://sandhold.superbased.app:48000/legal/terms" },
        dpa: { version: "d1", url: "https://sandhold.superbased.app:48000/legal/dpa" },
        lines: ["Creates a SandHold account for this machine on https://sandhold.superbased.app:48000.", "Pressing it accepts SandHold's Terms (x) and DPA (y)."],
      }}
    />,
  );
  assert.match(html, />Connect</);
  assert.match(html, /Creates a SandHold account for this machine/);
  assert.match(html, /href="https:\/\/sandhold\.superbased\.app:48000\/legal\/terms"/);
  assert.doesNotMatch(html, /create your account with an email, a password and a code from an authenticator app/);
  assert.doesNotMatch(html, /Pressing it accepts SandHold's Terms \(x\)/);
});

test("not connected, an older node: the sign-in page as before", () => {
  const html = renderToStaticMarkup(
    <SandholdConnect
      place={none}
      account={{ needed: true, node: "https://old.example", one_step: false, browser: true, open: false, terms: { version: "", url: "" }, dpa: { version: "", url: "" }, lines: ["This SandHold node (https://old.example) has no one-step sign-up yet."] }}
    />,
  );
  assert.match(html, /create your account with an email, a password and a code from an authenticator app/);
  assert.doesNotMatch(html, /Creates a SandHold account/);
});
