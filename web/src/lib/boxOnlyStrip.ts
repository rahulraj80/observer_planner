import type { PreflightStrip } from "./toolInstall.ts";

// boxOnlyStrip is the availability strip for a launch into a hosted box
// (SandHold, the cloud rows): the box installs its own copy of the agent at
// its first start, so a tool missing here is a fact, not a blocker, and no
// installer is offered (2026-12-15 demo: "aider is not installed. Install it
// with ..." read as a blocker for a SandHold run).
export function boxOnlyStrip(
  strip: PreflightStrip | null,
  boxOnly: boolean,
  tool: string,
): PreflightStrip | null {
  if (!boxOnly || !strip || !strip.blocking) return strip;
  return {
    ...strip,
    tone: "info",
    blocking: false,
    offerInstall: false,
    headline: `${tool} is not installed on this machine. Not needed for this launch: the box installs its own copy at its first start.`,
  };
}
