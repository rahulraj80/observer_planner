import { useState } from "react";
import { Card, Select } from "@/components/primitives";
import { useApi } from "@/lib/useApi";
import { fmtInt, fmtPct, fmtUSD } from "@/lib/format";
import { modelLabel } from "@/lib/modelLabel";
import {
  REPORT_CACHE_PATH,
  REPORT_ERRORS_PATH,
  REPORT_LATENCY_PATH,
  fmtMs,
  type CacheReport,
  type ErrorsReport,
  type LatencyReport,
} from "@/lib/cliTwinsPlanner";

// ReportsCard - Settings > Health "Latency, errors and cache by model": the
// web twins of `observer report latency | errors | cache` (T23d). The same
// three self-hosted reports the verbs print, read from api_turns over the
// chosen window. Read-only.

const DAYS = [
  { value: "7", label: "Last 7 days" },
  { value: "30", label: "Last 30 days" },
  { value: "90", label: "Last 90 days" },
];

const th = "px-2 py-1 text-left font-medium";
const td = "px-2 py-1";

export function ReportsCard() {
  const [days, setDays] = useState("30");
  const latency = useApi<LatencyReport>(REPORT_LATENCY_PATH, { days }, [days]);
  const errors = useApi<ErrorsReport>(REPORT_ERRORS_PATH, { days }, [days]);
  const cache = useApi<CacheReport>(REPORT_CACHE_PATH, { days }, [days]);
  const lat = latency.data?.cells ?? [];
  const errs = errors.data?.items ?? [];
  const classes = errors.data?.error_classes ?? [];
  const saved = cache.data?.by_model ?? [];

  return (
    <Card
      id="settings-reports"
      title="Latency, errors and cache by model"
      sub="Response times, error rates and cache savings per model, from the turns the proxy captured."
      actions={<Select aria-label="Window" value={days} onChange={(e) => setDays(e.target.value)} options={DAYS} />}
    >
      <div className="space-y-4 text-[12px]">
        <section>
          <h3 className="mb-1 font-medium text-fg-1">Latency</h3>
          {lat.length === 0 ? (
            <p className="text-fg-3">No timed turns in this window.</p>
          ) : (
            <table className="w-full text-[11.5px]" data-testid="report-latency">
              <thead className="text-fg-3">
                <tr>
                  <th className={th}>Model</th>
                  <th className={th}>Kind</th>
                  <th className={th}>Turns</th>
                  <th className={th}>First token p50 / p95</th>
                  <th className={th}>Total p50 / p95</th>
                </tr>
              </thead>
              <tbody>
                {lat.map((c) => (
                  <tr key={`${c.model}|${c.provider}|${c.kind}`} className="border-t border-line-2">
                    <td className={`${td} font-mono`}>{modelLabel(c.model)}</td>
                    <td className={td}>{c.kind}</td>
                    <td className={td}>{fmtInt(c.turns)}</td>
                    <td className={td}>
                      {fmtMs(c.ttft_p50_ms)} / {fmtMs(c.ttft_p95_ms)}
                    </td>
                    <td className={td}>
                      {fmtMs(c.total_p50_ms)} / {fmtMs(c.total_p95_ms)}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </section>
        <section>
          <h3 className="mb-1 font-medium text-fg-1">Errors</h3>
          {errors.data && (
            <p className="text-fg-2">
              {fmtInt(errors.data.summary.error_count)} errors in {fmtInt(errors.data.summary.turns)} turns ({fmtPct(errors.data.summary.error_rate)}).
            </p>
          )}
          {errs.length > 0 && (
            <table className="w-full text-[11.5px]" data-testid="report-errors">
              <thead className="text-fg-3">
                <tr>
                  <th className={th}>Model</th>
                  <th className={th}>Kind</th>
                  <th className={th}>Turns</th>
                  <th className={th}>Errors</th>
                  <th className={th}>Rate</th>
                </tr>
              </thead>
              <tbody>
                {errs.map((c) => (
                  <tr key={`${c.model}|${c.provider}|${c.kind}`} className="border-t border-line-2">
                    <td className={`${td} font-mono`}>{modelLabel(c.model)}</td>
                    <td className={td}>{c.kind}</td>
                    <td className={td}>{fmtInt(c.turns)}</td>
                    <td className={td}>{fmtInt(c.error_count)}</td>
                    <td className={td}>{fmtPct(c.error_rate)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          {classes.length > 0 && (
            <p className="mt-1 text-fg-3">Most common: {classes.map((c) => `${c.error_class} (${fmtInt(c.count)})`).join(", ")}</p>
          )}
        </section>
        <section>
          <h3 className="mb-1 font-medium text-fg-1">Cache savings</h3>
          {cache.data && (
            <p className="text-fg-2">
              {fmtUSD(cache.data.summary.savings_usd)} saved by reading {fmtInt(cache.data.summary.cache_read_tokens)} tokens from cache.
            </p>
          )}
          {saved.length > 0 && (
            <table className="w-full text-[11.5px]" data-testid="report-cache">
              <thead className="text-fg-3">
                <tr>
                  <th className={th}>Model</th>
                  <th className={th}>Turns</th>
                  <th className={th}>Saved</th>
                  <th className={th}>Cache reads</th>
                </tr>
              </thead>
              <tbody>
                {saved.map((c) => (
                  <tr key={`${c.model}|${c.provider}`} className="border-t border-line-2">
                    <td className={`${td} font-mono`}>{modelLabel(c.model)}</td>
                    <td className={td}>{fmtInt(c.turns)}</td>
                    <td className={td}>{fmtUSD(c.savings_usd)}</td>
                    <td className={td}>{fmtInt(c.cache_read_tokens)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </section>
      </div>
    </Card>
  );
}
