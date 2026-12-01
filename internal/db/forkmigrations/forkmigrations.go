// Package forkmigrations embeds the node store's fork-owned migration track
// (internal/migplan/forktrack): the observer_planner fork's own schema
// steps, kept out of upstream's numbered lineage in internal/db/migrations.
// The node runner (internal/db) applies them after upstream's steps and
// records them as schema_meta "fork_migration:<n>".
//
// F001-F007 are Briefing through the session-summaries index, F008/F009 the
// telemetry rail's staging tables. Pre-track builds ran them as
// upstream-lineage steps 078-085, 164-170, 212-218, 249-257 and last 262-270;
// internal/db/forklineage.go moves a store's 262-270 records here.
//
// A step here is never edited once a store ran it, and every step must be
// idempotent against any upstream head: it runs after whatever upstream
// steps the store holds (single-line ADD COLUMNs over an existing column are
// skipped by dropExistingAddColumns). A new fork step is the next F
// number; never renumber, never move one into upstream's directory.
//
// If upstream adopts this code: an upstream store has none of the fork's
// tables, so the transition never fires there and the fork track runs once
// and is recorded. Upstream's version record, pins and contiguity checks see
// only upstream steps, and its own 262 onward apply normally on every store.
// Keep forklineage.go's transition and generation tables unchanged (stores
// in the field carry those numbers); roll a migrated store back by
// restoring a copy, never with an older binary.
package forkmigrations

import "embed"

// Files holds the fork track's F<NNN>_<name>.sql files.
//
//go:embed *.sql
var Files embed.FS
