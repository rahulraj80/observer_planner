import { test } from "node:test";
import assert from "node:assert/strict";
import { modelLabel } from "./modelLabel.ts";

test("modelLabel keeps a model name", () => {
  assert.equal(modelLabel("claude-sonnet-4-6"), "claude-sonnet-4-6");
});

test("modelLabel names an empty model (a request the proxy could not read)", () => {
  for (const m of ["", "  ", null, undefined]) assert.equal(modelLabel(m), "(unknown model)");
});
