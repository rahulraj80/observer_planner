// Render tests of the Terminals > Sandboxes tab's views (react-dom/server
// under node's test runner, scripts/test-components.mjs). The views take
// their data as props.

import { test } from "node:test";
import assert from "node:assert/strict";
import { renderToStaticMarkup } from "react-dom/server";
import {
  AdvisorView,
  PlacesView,
  RunsView,
  type SandholdPlace,
} from "@/components/SandboxesTab";
import type { SandboxAvailability } from "@/lib/types";

const consoleError = console.error;
console.error = (...args: unknown[]) => {
  if (
    typeof args[0] === "string" &&
    args[0].includes("useLayoutEffect does nothing on the server")
  )
    return;
  consoleError(...args);
};

const probe = {
  available: true,
  default_on: false,
  backends: [
    {
      id: "bwrap",
      label: "bubblewrap",
      class: "process",
      location: "local",
      maturity: "shipped",
      available: true,
      enabled: true,
      beta: false,
      component: "terminals.sandbox",
    },
    {
      id: "oci-runc",
      label: "Docker or Podman",
      class: "container",
      location: "local",
      maturity: "preview",
      available: false,
      verdict: "binary_missing",
      reason: "docker is not installed",
      enabled: true,
      beta: true,
      component: "terminals.sandbox.oci",
    },
    {
      id: "sandhold",
      label: "SandHold",
      class: "container",
      location: "remote",
      maturity: "preview",
      available: false,
      enabled: false,
      beta: true,
      component: "terminals.sandbox.sandhold",
    },
    {
      id: "future",
      label: "Planned row",
      class: "hw_vm",
      location: "local",
      maturity: "planned",
      available: false,
      enabled: false,
      beta: true,
      component: "x",
    },
  ],
} as SandboxAvailability;

const connected: SandholdPlace = {
  connected: true,
  node: "https://sandhold.example.com",
  user: "alice",
  org: "acme",
  expires_at: "2026-12-11T00:00:00Z",
  key_store: "this machine's keychain (service sbo-sandbox-sandhold-v1)",
  offers: [
    { tier: "shared", title: "Shared", networks: ["none", "limited"] },
    {
      tier: "vault",
      title: "Vault",
      means: "its own kernel in a virtual machine",
      networks: ["none", "limited", "open"],
    },
  ],
  component_active: true,
  connect_command: "observer sandbox connect",
  confirm_token: "t",
  default_node: "https://sandhold.superbased.app:48000",
};

test("places: this machine's rows in SandHold's words, the node, and how to connect another", () => {
  const html = renderToStaticMarkup(
    <PlacesView probe={probe} place={connected} />,
  );
  assert.match(html, /bubblewrap/);
  assert.match(html, />Shared</);
  assert.match(html, /proven/);
  assert.match(html, /Docker or Podman/);
  assert.match(html, /beta/);
  assert.match(html, /docker is not installed/);
  assert.doesNotMatch(
    html,
    /data-backend="sandhold"/,
    "the remote row is the node card's",
  );
  assert.doesNotMatch(html, /Planned row/);
  assert.match(html, /https:\/\/sandhold\.example\.com/);
  assert.match(html, /signed in as <span[^>]*>alice<\/span>/);
  assert.match(html, /network None, Limited, Open/);
  assert.match(html, /observer sandbox connect</);
  assert.match(html, /observer sandbox connect &lt;node-url&gt;/);
  assert.match(html, />Disconnect</, "the card disconnects from here");
  assert.match(html, /Key kept in this machine&#x27;s keychain/);
  assert.doesNotMatch(html, /as a member of your Observer org/);
  assert.doesNotMatch(html, /Runs cannot go there yet/);
});

test("places: the free offer before connecting, and the account's plan after", () => {
  const offer =
    "Start free with no card: $10 of credit for 14 days on Sealed sandboxes. Pass a $1 card check (refunded at once) for a verified month: up to $80 of use in your first 30 days, Vault included.";
  const none = renderToStaticMarkup(
    <PlacesView
      probe={probe}
      place={{ ...connected, connected: false, offers: [], offer }}
    />,
  );
  assert.match(none, /Start free with no card: \$10 of credit for 14 days/);
  assert.match(none, /create your account with an email, a password and a code from an authenticator app/);
  assert.match(none, /sandhold\.superbased\.app:48000/);
  const plan = {
    summary: "Starter: $7.50 of credit left, 12 days left (until 9 Dec 2026).",
    grant: "starter",
    grant_until: "2026-12-09T00:00:00Z",
    in_free_month: true,
    days_left: 28,
    card_gate: true,
    skips_left: 0,
    card_skips: 0,
    card_needed: false,
    card: "none",
    card_line:
      "Add a card for a verified month (checked with a $1 charge, refunded at once): up to $80 of use in your first 30 days, Vault included, at https://sandhold.example.com/app/#/billing.",
    expect: "The $1.00 card check is refunded at once.",
    add_card_url: "https://sandhold.example.com/app/#/billing",
  };
  const ok = renderToStaticMarkup(
    <PlacesView
      probe={probe}
      place={{ ...connected, plan }}
      onRefreshPlan={() => {}}
    />,
  );
  assert.match(ok, /12 days left/);
  assert.match(ok, /Add a card for a verified month/);
  assert.match(ok, /What to expect: The \$1\.00 card check is refunded at once\./);
  assert.match(
    ok,
    /href="https:\/\/sandhold\.example\.com\/app\/#\/billing"[^>]*>Add a card/,
  );
  assert.match(ok, />Refresh</);
  assert.doesNotMatch(ok, /p-2 border-warn/);
  const needed = renderToStaticMarkup(
    <PlacesView
      probe={probe}
      place={{
        ...connected,
        plan: {
          ...plan,
          card_needed: true,
          skips_left: 0,
          card_line: "Your Starter credit has ended. Add a card to keep going",
        },
      }}
    />,
  );
  assert.match(needed, /p-2 border-warn/);
  assert.match(needed, /Your Starter credit has ended/);
  // A card page on another site is never linked.
  const elsewhere = renderToStaticMarkup(
    <PlacesView
      probe={probe}
      place={{
        ...connected,
        plan: { ...plan, add_card_url: "https://evil.example/app/#/billing" },
      }}
    />,
  );
  assert.doesNotMatch(elsewhere, /evil\.example/);
  const checked = renderToStaticMarkup(
    <PlacesView
      probe={probe}
      place={{
        ...connected,
        plan: { ...plan, card: "checked", card_line: "" },
      }}
    />,
  );
  assert.doesNotMatch(checked, />Add a card</);
});

test("places: no node, a node whose component is off, and a build without SandHold", () => {
  const none = renderToStaticMarkup(
    <PlacesView
      probe={probe}
      place={{ ...connected, connected: false, offers: [] }}
    />,
  );
  assert.match(none, /No node is connected/);
  const off = renderToStaticMarkup(
    <PlacesView
      probe={probe}
      place={{ ...connected, component_active: false }}
    />,
  );
  assert.match(off, /Runs cannot go there yet/);
  const missing = renderToStaticMarkup(
    <PlacesView probe={probe} place={null} placeMissing />,
  );
  assert.match(missing, /not part of this build/);
});

const noop = () => {};
const advisor = (over: Partial<Parameters<typeof AdvisorView>[0]>) =>
  renderToStaticMarkup(
    <AdvisorView
      place={connected}
      questions={null}
      answers={{ runs: "", trust: "", reach: [] }}
      extraHosts=""
      advice={null}
      busy=""
      err={null}
      onAsk={noop}
      onAnswer={noop}
      onExtraHosts={noop}
      onAdvise={noop}
      {...over}
    />,
  );

test("advisor: says how to connect when no node is connected", () => {
  const html = advisor({ place: { ...connected, connected: false } });
  assert.match(html, />Connect</, "the advisor connects from here");
  assert.doesNotMatch(html, /Ask the node its questions/);
});

test("advisor: the questions, the advice and the node's refusal", () => {
  assert.match(advisor({}), /Ask the node its questions/);
  const questions = [
    {
      id: "runs",
      ask: "What will run in it?",
      choices: [{ id: "agent", label: "An AI agent at work" }],
    },
    {
      id: "trust",
      ask: "How much do you trust the code?",
      choices: [{ id: "generated", label: "Code an AI wrote" }],
    },
    {
      id: "reach",
      ask: "What must it reach on the network?",
      choices: [
        {
          id: "npm",
          label: "JavaScript packages (npm)",
          hosts: ["registry.npmjs.org"],
        },
      ],
    },
  ];
  const asked = advisor({
    questions,
    answers: { runs: "agent", trust: "", reach: ["npm"] },
  });
  assert.match(asked, /1\. What will run in it\?/);
  assert.match(asked, /aria-pressed="true"[^>]*>An AI agent at work/);
  assert.match(asked, /title="registry\.npmjs\.org"/);
  assert.match(asked, /Answer the first two questions/);
  const advised = advisor({
    questions,
    answers: { runs: "agent", trust: "generated", reach: [] },
    advice: {
      isolation: "shielded",
      isolationMeans: "a hardened container on the host's kernel",
      network: "limited",
      command:
        "sandhold create --isolation shielded --allow registry.npmjs.org",
      why: [
        {
          about: "isolation",
          choice: "Shielded: a hardened container",
          because: "Nobody has checked this code.",
        },
      ],
      limits: ["Shares the host's kernel"],
    },
  });
  assert.match(advised, /Advised: Shielded, network Limited/);
  assert.match(advised, /Nobody has checked this code\./);
  assert.match(
    advised,
    /What it gives up: <\/span><span[^>]*>Shares the host&#x27;s kernel/,
  );
  assert.match(advised, /sandhold create --isolation shielded/);
  const refused = advisor({
    err: {
      error: 'trust "maybe" is not one of the answers',
      fix: "say own, generated or unknown",
    },
  });
  assert.match(refused, /role="alert"/);
  assert.match(refused, /To fix: say own, generated or unknown/);
});

test("recent runs: backend, isolation, network, status, duration, findings", () => {
  const html = renderToStaticMarkup(
    <RunsView
      runs={[
        {
          run_id: "run-node-1",
          tool: "claude-code",
          kind: "fresh",
          launched_at: "2026-11-11T10:00:00Z",
          state: "ended",
          exit_code: 0,
          duration_seconds: 840,
          backend: "sandhold",
          isolation_class: "container",
          egress_tier: "proxy_only",
          refused: 2,
        },
        {
          run_id: "run-local-1",
          tool: "claude-code",
          kind: "fresh",
          launched_at: "2026-11-11T09:00:00Z",
          state: "running",
          backend: "bwrap",
          isolation_class: "process",
          egress_tier: "none",
        },
      ]}
    />,
  );
  assert.match(html, /SandHold node/);
  assert.match(html, /This machine \(bwrap\)/);
  assert.match(html, />Shielded</);
  assert.match(html, />Limited</);
  assert.match(html, /ended, exit 0/);
  assert.match(html, /14 min/);
  assert.match(html, /2 connections refused/);
  const local = html.slice(html.indexOf('data-run="run-local-1"'));
  assert.match(
    local,
    /<td class="px-2 py-1\.5 "><\/td>/,
    "a run with nothing on record shows nothing",
  );
  assert.match(
    renderToStaticMarkup(<RunsView runs={[]} />),
    /No sandboxed runs yet/,
  );
});

test("Open in SandHold is a button, and the card's words fit each connection kind", () => {
  const key = renderToStaticMarkup(<PlacesView probe={probe} place={{ ...connected, via: "key" }} />);
  assert.match(key, /<button[^>]*>Open in SandHold<\/button>/);
  assert.doesNotMatch(key, /href="https:\/\/sandhold\.example\.com\/app\/"/);
  assert.match(key, /sign-in link with the key it keeps/);
  const org = renderToStaticMarkup(
    <PlacesView probe={probe} place={{ ...connected, via: "org", issuer: "https://sts.acme.example", key_store: undefined, expires_at: undefined }} />,
  );
  assert.match(org, /<button[^>]*>Open in SandHold<\/button>/);
  assert.match(org, /short-lived token from your org/);
  assert.doesNotMatch(org, /the key (it|Observer) keeps|Disconnect revokes the key/);
  const env = renderToStaticMarkup(<PlacesView probe={probe} place={{ ...connected, via: "env", key_store: undefined }} />);
  assert.match(env, /SANDHOLD_API_KEY from the daemon/);
  for (const html of [key, org, env]) assert.doesNotMatch(html, /\bSSH\b|invite/i);
});

test("advisor: the note on asking the node names the org's token, not a key, for an org member", () => {
  const html = advisor({ place: { ...connected, via: "org" } });
  assert.match(html, /a short-lived token from your org/);
  assert.doesNotMatch(html, /the key Observer keeps/);
});
