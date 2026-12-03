import { useState } from "react";
import { Link as RouterLink } from "react-router-dom";
import { useApi } from "@/lib/useApi";
import { Icon } from "@/components/primitives";
import { Activity, X } from "lucide-react";
import { endpointHost } from "@/lib/telemetryApi";

// TelemetryNoticeBanner — the one-time notice that usage telemetry is on
// (telemetry plan Step 5.7: the content-free baseline tier is on by default
// for every install, with a notice). Version 2 (Rahul, 2026-12-03) leads with
// what it gives the person: their machines and usage on the telemetry
// server's web page, linked across devices, to compare; then one plain line
// on what is and is never sent and how to turn it off. It reads GET
// /api/telemetry/notice (posture only) and shows while telemetry is active
// until dismissed. Dismissal persists per notice version in localStorage
// (`sb_telemetry_notice_v<N>`), so a changed notice shows once more.

type Notice = { active: boolean; tier: string; endpoint: string; version: number };

const keyFor = (v: number) => `sb_telemetry_notice_v${v}`;

function dismissedFor(v: number): boolean {
  try {
    return localStorage.getItem(keyFor(v)) === "1";
  } catch {
    return false;
  }
}

export function TelemetryNoticeBanner() {
  const notice = useApi<Notice>("/api/telemetry/notice");
  const [hidden, setHidden] = useState(false);
  const n = notice.data;
  if (hidden || n == null || !n.active || dismissedFor(n.version)) return null;

  const dismiss = () => {
    try {
      localStorage.setItem(keyFor(n.version), "1");
    } catch {
      // ignore: worst case it shows again next load
    }
    setHidden(true);
  };
  const host = endpointHost(n.endpoint);

  return (
    <section className="flex items-start gap-3 rounded-3 border border-line-2 bg-bg-2 px-4 py-2.5" data-testid="telemetry-notice">
      <Icon icon={Activity} size="sm" className="mt-0.5 shrink-0 text-accent" />
      <div className="min-w-0 flex-1 text-[12px] text-fg-2">
        <p>
          <span className="font-semibold text-fg-1">See all your machines in one place.</span> Usage telemetry is on, so
          this machine and your usage show on <span className="font-medium">{host}</span>. Link your other machines with
          one code to see them together from any device and compare your sessions, prompts, tool calls and tokens over
          time.
        </p>
        <p className="mt-1 text-fg-3">
          It sends only content-free counts, sizes and timings about every 15 minutes, never prompts, code, file paths or
          project names, under an install id made on this machine. Turn it off any time in Settings, Account, or with{" "}
          <span className="font-mono">observer telemetry consent off</span>.
        </p>
        <div className="mt-1.5 flex flex-wrap items-center gap-3">
          <RouterLink
            to="/settings?section=account#telemetry"
            onClick={dismiss}
            className="text-[11.5px] font-medium text-accent hover:underline"
          >
            Link my machines
          </RouterLink>
          <button type="button" onClick={dismiss} className="text-[11.5px] text-fg-3 hover:text-fg-1">
            Got it
          </button>
        </div>
      </div>
      <button
        type="button"
        onClick={dismiss}
        className="shrink-0 text-[11px] text-fg-4 hover:text-fg-2"
        aria-label="Dismiss"
      >
        <Icon icon={X} size="xs" />
      </button>
    </section>
  );
}
