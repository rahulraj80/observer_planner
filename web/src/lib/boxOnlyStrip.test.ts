import assert from "node:assert/strict";
import test from "node:test";

import { boxOnlyStrip } from "./boxOnlyStrip.ts";
import type { PreflightStrip } from "./toolInstall.ts";

const missing: PreflightStrip = {
  render: true,
  tone: "warn",
  blocking: true,
  offerInstall: true,
  headline: "aider is not installed.",
  notes: ["note"],
};

test("a hosted box launch says a missing tool is not needed, with no installer", () => {
  const s = boxOnlyStrip(missing, true, "aider")!;
  assert.equal(s.blocking, false);
  assert.equal(s.offerInstall, false);
  assert.equal(s.tone, "info");
  assert.match(s.headline, /Not needed for this launch/);
  assert.deepEqual(s.notes, ["note"]);
});

test("a launch on this machine keeps the strip as it was", () => {
  assert.equal(boxOnlyStrip(missing, false, "aider"), missing);
  assert.equal(boxOnlyStrip(null, true, "aider"), null);
  const ok = { ...missing, blocking: false, offerInstall: false };
  assert.equal(boxOnlyStrip(ok, true, "aider"), ok);
});
