// Package telemetrygate is the one place that decides whether usage
// telemetry may run on this machine: collect, stage and send.
//
// The decision is an ordered rule table walked top-down (Decide). It reads
// local facts only, which the caller gathers (cmd/observer/telemetry_gate.go):
// the OBSERVER_TELEMETRY kill switch, the [telemetry] loop switch and tier, and
// the consent the person recorded (`observer telemetry consent <tier>` or the
// dashboard switch).
//
// The ruling the table encodes (Rahul, 2026-12-14 and 2026-12-15, decision
// baseline-telemetry-default-everywhere; a fork delta over upstream's v1.49.1
// and v1.49.2 rows):
//
//   - Four tiers: off, baseline, enrichment and deep (plus the narrower error
//     tier and the legacy "usage" label, which reads baseline).
//   - Usage telemetry is on by default at the content-free baseline tier
//     everywhere: every edition, whether or not the machine is signed in to
//     SuperBased Cloud, organization-managed nodes included. There is no
//     sign-in row: upstream's signed-in and sign-in-unknown rows are removed.
//   - The one-time notice is shown once (a terminal, the dashboard banner,
//     VS Code) and recorded, but it never holds a batch back: there is no
//     notice row.
//   - enrichment and deep run only on the person's recorded consent for that
//     tier.
//   - Unchanged: the kill switch, [telemetry] enabled = false and tier off
//     stop it, and the server's answers below only lower or pause it.
//
// After the local rows come the telemetry server's last answers, which only
// the running daemon knows (Facts.Server): a stop answer (403, 410) and a
// consent ceiling of off (the server paused ingest). They never turn
// telemetry on or raise its tier; they say why a machine whose own settings
// allow telemetry is not sending now, so every status surface shows the
// effective state (v1.49.2, node e2e F3).
//
// The package is pure: no database, network, file or environment access
// (pinned by imports_test.go). Higher tiers (enrichment, deep) always need a
// recorded consent in any case; the consent command enforces that, and the
// table treats any tier without a matching receipt as the default.
package telemetrygate
