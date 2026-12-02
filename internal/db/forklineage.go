package db

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"
	"strings"

	"github.com/marmutapp/superbased-observer/internal/db/forkmigrations"
	"github.com/marmutapp/superbased-observer/internal/db/migrations"
	"github.com/marmutapp/superbased-observer/internal/migplan"
	"github.com/marmutapp/superbased-observer/internal/migplan/forktrack"
	"github.com/marmutapp/superbased-observer/internal/migplan/forktrack/sqlitetrack"
)

// observer_planner fork lineage.
//
// The fork numbers its own migrations after upstream's highest, and upstream
// has four times since shipped DIFFERENT migrations under the fork's numbers:
//
//   - Builds before 2026-10-17 ran the fork's steps as 078-085; upstream
//     later used 078-163.
//   - Builds from 2026-10-17 to 2026-11-01 ran them as 164-170; upstream's
//     v1.37 release used 164-211.
//   - Builds from 2026-11-01 to 2026-11-11 ran them as 212-218; upstream's
//     v1.38 release used 212, 215 and 217-248.
//   - Builds from 2026-11-11 to 2026-11-25 ran them as 249-255 and the
//     telemetry rail's two steps as 256-257; upstream's v1.39 to v1.43.1
//     releases used 250, 251, 253-256 and 259-261, and reserve 249, 252,
//     257 and 258 for lines not merged yet.
//
// A store from one of the first two generations is pre-ledger (its runner
// kept only the 'version' record), so the ledger would adopt upstream's
// same-numbered steps as applied without running them. A store from the
// third generation has a ledger whose per-step records 212-218 describe the
// fork's steps, so the plan would read upstream's 212, 215, 217 and 218 as
// recorded and skip them; a store from the fourth has fork records 249-257,
// so upstream's 250, 251 and 253-256 would be skipped the same way. reconcileForkLineage rewinds such a store to the
// last step both lineages share, so upstream's steps from there on run, and
// dropExistingAddColumns lets the renumbered fork migrations run again over
// columns the old build already added.
//
// Fork-owned track (2026-11-29). 262-270 were the last upstream numbers the
// fork used: its steps now live in internal/db/forkmigrations as F001-F009
// (internal/migplan/forktrack), recorded as schema_meta "fork_migration:<n>"
// and applied after upstream's steps. forkTrackTransition moves a store's
// 262-270 records there once. A store that holds any fork-track record has
// been through every repair in this file and is never reconciled again:
// upstream's own 262 onward then apply normally.

// forkGeneration is one old numbering of the fork's migrations: a store
// whose records are in (base, max] and that holds the fork-only
// briefing_snapshots table was written by that generation's builds.
type forkGeneration struct {
	base int // last version both lineages shared
	max  int // highest version that generation's builds recorded
	// marker is 0 for a pre-ledger generation, recognised by its version
	// record alone. For a generation whose builds kept the per-step ledger
	// it is a step number in (base, max] that the public upstream lineage
	// does not carry: upstream retired 213, 214 and 216 at its own main
	// merge (P-247, see lateSteps in db.go), so on a store that also holds
	// briefing_snapshots a 'migration:213' record is the fork's
	// analysis_calls step.
	marker int
	// next is the first step of the numbering that replaced a ledgered
	// generation. A store with a 'migration:<next>' record has been through
	// this reconcile, or was never the generation's: an unreleased upstream
	// build also left 213, 214 and 216 records (TestMergeMainLedgerShapes
	// keeps them as orphans), and once a current fork build has migrated
	// such a store it holds briefing_snapshots too. It never changes, even
	// when the fork is renumbered again; a later generation's rewind deletes
	// this record, so the next of every LATER ledgered generation counts as
	// moved too (movedKeys).
	next int
}

// forkGenerations is walked top-down; the ranges do not overlap.
var forkGenerations = []forkGeneration{
	{base: 77, max: 85},                           // fork steps as 078-085 (before 2026-10-17)
	{base: 163, max: 170},                         // fork steps as 164-170 (2026-10-17 to 2026-11-01)
	{base: 211, max: 218, marker: 213, next: 249}, // fork steps as 212-218 (2026-11-01 to 2026-11-11), ledgered
	// Fork steps as 249-257 (2026-11-11 to 2026-11-25), ledgered. The
	// marker 249 is the fork's briefing_snapshots step, recorded on every
	// store of the generation (256 and 257 only since the telemetry merge).
	// Upstream reserves 249 for a line not merged yet; should it ship one,
	// a store this build migrated is on the fork track and is left alone.
	{base: 248, max: 257, marker: 249, next: 262},
}

// forkTrackTransition moves the fork's steps from the last numbers the
// pre-track builds used (262-270, builds of 2026-11-25 to 2026-11-29: Briefing
// through the summaries index, then the telemetry rail's staging tables) into
// the fork-owned track as F001-F009. It never changes: a store still on those
// records can turn up at any later upgrade.
var forkTrackTransition = forktrack.Transition{
	Base: 261,
	Moves: []forktrack.Move{
		{From: 262, To: 1},
		{From: 263, To: 2},
		{From: 264, To: 3},
		{From: 265, To: 4},
		{From: 266, To: 5},
		{From: 267, To: 6},
		{From: 268, To: 7},
		{From: 269, To: 8},
		{From: 270, To: 9},
	},
}

// forkStepRan, when set by a test, sees every fork-track step this build
// executes (nil in production).
var forkStepRan func(file string)

// reconcileForkLineage repairs a store an older fork build migrated under
// upstream numbers, inside the caller's migration transaction: an old
// renumbered generation is rewound to its base, and the last one (262-270)
// is moved to the fork track. A store already on the fork track (it holds
// fork-track records), an upstream store or a fresh database is untouched.
func reconcileForkLineage(ctx context.Context, conn *sql.Conn) error {
	started, err := sqlitetrack.Started(ctx, conn)
	if err != nil {
		return fmt.Errorf("db.reconcileForkLineage: %w", err)
	}
	if started {
		return nil
	}
	upstream262, err := upstreamRan262(ctx, conn)
	if err != nil {
		return err
	}
	if err := reconcileOldGenerations(ctx, conn, upstream262); err != nil {
		return err
	}
	if upstream262 {
		// An upstream binary (v1.45.0 or later) ran its own 262 on this
		// store, so the 262 record is upstream's and no fork step is
		// recorded at 262-270 (upstream would have skipped its 262 over the
		// fork's record and never created cloud_relay_state).
		return nil
	}
	return sqlitetrack.Transition(ctx, conn, forkTrackTransition, forkTableExists)
}

// upstreamStep262Table is the table upstream's own step 262
// (262_cloud_relay_state.sql, v1.45.0) creates. No pre-track fork build ever
// created it, so on a store that holds it a 'migration:262' record is
// upstream's step, not the fork's: neither the 249-257 generation's next nor
// a fork step for forkTrackTransition to move.
const upstreamStep262Table = "cloud_relay_state"

// upstreamRan262 reports whether upstream's own step 262 has run on the store.
func upstreamRan262(ctx context.Context, conn *sql.Conn) (bool, error) {
	var n int
	if err := conn.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, upstreamStep262Table,
	).Scan(&n); err != nil {
		return false, fmt.Errorf("db.reconcileForkLineage: probe upstream 262: %w", err)
	}
	return n > 0, nil
}

// forkTrackFor returns the fork track that goes with an upstream lineage:
// the embedded one for this binary's own lineage, nil for a synthetic
// lineage a test stages (an old fork build or a plain upstream binary,
// neither of which had the track).
func forkTrackFor(source fs.FS) fs.FS {
	if f, ok := source.(embed.FS); ok && f == migrations.Files {
		return forkmigrations.Files
	}
	return nil
}

// forkTrackPending reports whether the fork track has a step without a
// record on db; any read error reports pending.
func forkTrackPending(ctx context.Context, db *sql.DB, track fs.FS) bool {
	return sqlitetrack.Pending(ctx, db, track)
}

// applyForkTrack runs every fork-track step without a record, ascending,
// inside the caller's migration transaction, after upstream's steps, and
// records each as fork_migration:<n> = applied. Each replays over columns an
// older fork build already added (dropExistingAddColumns).
func applyForkTrack(ctx context.Context, conn *sql.Conn, track fs.FS) error {
	if err := sqlitetrack.Apply(ctx, conn, track, func(file, body string) error {
		sqlText, err := dropExistingAddColumns(ctx, conn, body)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		if forkStepRan != nil {
			forkStepRan(file)
		}
		if _, err := conn.ExecContext(ctx, sqlText); err != nil {
			return fmt.Errorf("exec %s: %w", file, err)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("db.runMigrations: %w", err)
	}
	return nil
}

// reconcileOldGenerations rewinds a store written by an old fork generation
// to that generation's base, inside the caller's migration transaction, so a
// failure later in the batch rolls the rewind back too.
//
// upstream262 says a 'migration:262' record is upstream's own step
// (upstreamRan262), so it does not show that a store left the 249-257
// generation.
func reconcileOldGenerations(ctx context.Context, conn *sql.Conn, upstream262 bool) error {
	var ledgered int
	if err := conn.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM schema_meta WHERE key = ?`, migplan.HorizonKey,
	).Scan(&ledgered); err != nil {
		return fmt.Errorf("db.reconcileForkLineage: probe ledger: %w", err)
	}
	var raw string
	err := conn.QueryRowContext(ctx, `SELECT value FROM schema_meta WHERE key = 'version'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("db.reconcileForkLineage: read version: %w", err)
	}
	applied, err := strconv.Atoi(raw)
	if err != nil {
		return fmt.Errorf("db.reconcileForkLineage: version %q: %w", raw, err)
	}
	for i, g := range forkGenerations {
		if (g.marker != 0) != (ledgered > 0) {
			continue
		}
		matches, err := g.wrote(ctx, conn, applied, movedKeys(i, upstream262))
		if err != nil {
			return err
		}
		if !matches {
			continue
		}
		hasFork, err := forkTableExists(ctx, conn)
		if err != nil {
			return err
		}
		if !hasFork {
			return nil // an upstream store in this range: nothing to reconcile
		}
		return g.rewind(ctx, conn, applied)
	}
	return nil
}

// wrote reports whether the store's records have the shape g's builds left.
// A pre-ledger generation is known by a version record in (base, max]. A
// ledgered one is known by its marker step record without a record of the
// numbering that replaced it, whatever the version record says: an upstream
// binary run on the store since then raises the version past max and leaves
// the fork's records in place.
func (g forkGeneration) wrote(ctx context.Context, conn *sql.Conn, applied int, moved []string) (bool, error) {
	if g.marker == 0 {
		return applied > g.base && applied <= g.max, nil
	}
	var marker int
	if err := conn.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM schema_meta WHERE key = ?`, migplan.StepKey(g.marker),
	).Scan(&marker); err != nil {
		return false, fmt.Errorf("db.reconcileForkLineage: probe marker: %w", err)
	}
	if marker == 0 {
		return false, nil
	}
	for _, key := range moved {
		var n int
		if err := conn.QueryRowContext(
			ctx,
			`SELECT COUNT(*) FROM schema_meta WHERE key = ?`, key,
		).Scan(&n); err != nil {
			return false, fmt.Errorf("db.reconcileForkLineage: probe moved: %w", err)
		}
		if n > 0 {
			return false, nil
		}
	}
	return true, nil
}

// movedKeys are the step records that show a store has left the ledgered
// generation at index i: its own next, and the next of every later ledgered
// generation (whose rewind deletes the earlier next record, which lies in
// its range). With upstream262 set, the 262 record is upstream's own step
// and is not one of them.
func movedKeys(i int, upstream262 bool) []string {
	var out []string
	for _, g := range forkGenerations[i:] {
		if g.marker != 0 && !(upstream262 && g.next == 262) {
			out = append(out, migplan.StepKey(g.next))
		}
	}
	return out
}

// rewind makes the plan run upstream's steps in (base, max]. A pre-ledger
// store gets its version record set to base, which becomes the ledger
// horizon. A ledgered store loses the fork's per-step records for the range;
// its version record goes back to base only when it is still inside the
// range, because a version record above the highest remaining step record
// would otherwise read as "a pre-ledger runner advanced the version record"
// (migplan's horizon rule) and adopt the range instead of running it.
func (g forkGeneration) rewind(ctx context.Context, conn *sql.Conn, applied int) error {
	if g.marker != 0 {
		for v := g.base + 1; v <= g.max; v++ {
			if _, err := conn.ExecContext(
				ctx,
				`DELETE FROM schema_meta WHERE key = ?`, migplan.StepKey(v),
			); err != nil {
				return fmt.Errorf("db.reconcileForkLineage: forget step %d: %w", v, err)
			}
		}
		if applied > g.max {
			return nil
		}
	}
	if _, err := conn.ExecContext(
		ctx,
		`UPDATE schema_meta SET value = ? WHERE key = 'version'`, strconv.Itoa(g.base),
	); err != nil {
		return fmt.Errorf("db.reconcileForkLineage: rewind: %w", err)
	}
	return nil
}

// forkTableExists probes for briefing_snapshots, the table only the fork's
// first migration (now fork-track F001) creates.
func forkTableExists(ctx context.Context, conn *sql.Conn) (bool, error) {
	var n int
	if err := conn.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'briefing_snapshots'`,
	).Scan(&n); err != nil {
		return false, fmt.Errorf("db.reconcileForkLineage: probe: %w", err)
	}
	return n > 0, nil
}

var addColumnRE = regexp.MustCompile(`(?im)^\s*ALTER\s+TABLE\s+(\w+)\s+ADD\s+COLUMN\s+(\w+)[^;]*;\s*$`)

// dropExistingAddColumns removes each single-line `ALTER TABLE t ADD COLUMN c
// ...;` statement whose column already exists, so a fork migration replayed on
// a store the old fork build already migrated does not fail with "duplicate
// column name". SQLite has no ADD COLUMN IF NOT EXISTS. Applied only to the
// fork track's steps; upstream migrations run unchanged.
func dropExistingAddColumns(ctx context.Context, conn *sql.Conn, sqlText string) (string, error) {
	var firstErr error
	out := addColumnRE.ReplaceAllStringFunc(sqlText, func(stmt string) string {
		m := addColumnRE.FindStringSubmatch(stmt)
		exists, err := forkColumnExists(ctx, conn, m[1], m[2])
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return stmt
		}
		if exists {
			return "-- (column already present) " + strings.TrimSpace(stmt)
		}
		return stmt
	})
	return out, firstErr
}

func forkColumnExists(ctx context.Context, conn *sql.Conn, table, column string) (bool, error) {
	var n int
	err := conn.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("db.columnExists %s.%s: %w", table, column, err)
	}
	return n > 0, nil
}
