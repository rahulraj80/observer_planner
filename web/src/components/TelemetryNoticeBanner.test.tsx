// Component test of the usage telemetry notice, version 2 (Rahul,
// 2026-12-03): it leads with what telemetry gives the person (their machines
// on the telemetry server's page, linked, compared), then one line on what
// is and is never sent and how to turn it off. Rendered with
// react-dom/server under node's test runner; the notice read is answered
// from the shared query cache.

import { before, test } from "node:test";
import assert from "node:assert/strict";
import { renderToStaticMarkup } from "react-dom/server";
import { MemoryRouter } from "react-router-dom";
import { TelemetryNoticeBanner } from "@/components/TelemetryNoticeBanner";
import { apiCache } from "@/lib/useApi";
import { buildUrl } from "@/lib/api";

before(async () => {
  await apiCache.fetch(buildUrl("/api/telemetry/notice"), async () => ({
    active: true,
    tier: "baseline",
    endpoint: "https://cloud.superbased.app",
    endpoint_source: "default",
    version: 2,
  }));
});

test("the notice leads with the benefit, then says what is sent and how to stop it", () => {
  const html = renderToStaticMarkup(
    <MemoryRouter>
      <TelemetryNoticeBanner />
    </MemoryRouter>,
  );
  assert.match(html, /See all your machines in one place/);
  assert.match(html, /cloud\.superbased\.app/);
  assert.match(html, /compare/);
  assert.match(html, /never prompts, code, file paths or\s+project names/);
  assert.match(html, /observer telemetry consent off/);
  assert.match(html, /href="\/settings\?section=account#telemetry"/);
  assert.ok(html.indexOf("See all your machines") < html.indexOf("content-free"), "benefit first, then what is sent");
});
