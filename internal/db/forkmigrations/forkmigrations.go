// Package forkmigrations embeds the node store's fork-owned migration track
// (internal/migplan/forktrack): this fork's own schema steps, kept out of
// upstream's numbered lineage in internal/db/migrations. The node runner
// (internal/db) applies them after upstream's steps and records them as
// schema_meta "fork_migration:<n>".
//
// One track for both forks (converged 2026-12-14):
//
//   - F001/F002 are the telemetry rail and F003 the org SandHold policy, as
//     the private fork numbered them. Pre-track private builds ran F001/F002
//     as upstream-lineage steps 148/149, 165/166, 212/213, 250/251 and last
//     262/263.
//   - F004-F010 are the observer_planner fork's steps (Briefing snapshots,
//     analysis calls, turn kind, license usage, dispatch benefit, cross
//     provider, the session summaries index), which the planner's own track
//     numbered F001-F007 (its F008/F009 were the telemetry rail, now F001/
//     F002). Pre-track planner builds ran them as 078-085, 164-170, 212-218,
//     249-257 and last 262-270.
//
// internal/db/forklineage.go tells the two lineages apart from the store
// itself and moves either onto this numbering once (fork_migration_lineage).
//
// A step here is never edited once a store ran it, and every step must be
// idempotent against any upstream head and against a store that already
// holds its objects: it runs after whatever upstream steps the store holds,
// single-line ADD COLUMNs over an existing column are skipped
// (dropExistingAddColumns), and a declared +observer:tolerate-error is
// honoured. A new fork step is the next F number; never renumber, never move
// one into upstream's directory.
package forkmigrations

import "embed"

// Files holds the fork track's F<NNN>_<name>.sql files.
//
//go:embed *.sql
var Files embed.FS
