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

// Fork lineage (rahulraj80/superbased-observer-private, which also builds
// the observer_planner individual edition).
//
// The fork's telemetry rail ships as two migrations of its own
// (telemetry_staging, telemetry_staged_dedup), numbered after upstream's
// highest. Upstream has four times since shipped DIFFERENT migrations under
// the fork's numbers:
//
//   - Builds before 2026-10-17 ran them as 148/149; upstream later used
//     148 (org_display_policy) and 149 (tool_installs) onward.
//   - Builds from 2026-10-17 to 2026-11-01 ran them as 165/166 (plus 167, the
//     foreign-key child indexes, which upstream later shipped as 211); upstream
//     used 165 (project_commits.patch_fp) onward.
//   - Builds from 2026-11-01 to 2026-11-11 ran them as 212/213; upstream's
//     1.38.0 uses 212 (process_capture_budget) and retired 213.
//   - Builds from 2026-11-11 to 2026-11-25 ran them as 250/251; upstream's
//     1.43 uses 250 (sessions.authority_org_key) and 251
//     (local_session_holds).
//
// A store from one of the first two generations is pre-ledger (its runner
// kept only the 'version' record), so the ledger would adopt upstream's
// same-numbered steps as applied without running them. A store from the third
// or fourth generation has a ledger whose per-step record (212, 250)
// describes the fork's step, so the plan would read upstream's step as
// recorded and skip it.
// reconcileForkLineage rewinds such a store to the last step both lineages
// share, so upstream's steps from there on run. The fork's migrations now
// live at 262/263 (upstream's head is 261): 262 is idempotent and 263
// carries a +observer:tolerate-error directive for the column it restates.
//
// Fork-owned track (2026-11-29). 262/263 were the last upstream numbers the
// fork used: its steps now live in internal/db/forkmigrations as F001/F002
// (internal/migplan/forktrack), recorded as schema_meta "fork_migration:<n>"
// and applied after upstream's steps. forkTrackTransition moves a store's
// 262/263 records there once. A store that holds any fork-track record has
// been through every repair in this file and is never reconciled again:
// upstream's own 262 onward then apply normally.
//
// Converged track (2026-12-14). The observer_planner fork (the individual
// build) kept a fork track of its own, F001-F009, whose numbers meant other
// steps (plannerForkGenerations, plannerForkTrackTransition). Both forks now
// build from this repository with one track (internal/db/forkmigrations):
// F001-F003 keep the private numbers and the planner's F001-F007 follow as
// F004-F010 (its F008/F009 were the telemetry rail, F001/F002 here).
// reconcileForkLineage tells the lineages apart from the store itself: the
// planner's every store holds briefing_snapshots, which no private build
// created, so such a store takes the planner's repairs and then has its
// records renumbered (plannerToUnified); any other store takes the private
// repairs. Either way it then gets the fork_migration_lineage record and is
// never reconciled again. Every step on the track is idempotent, so a record
// the remap cannot vouch for is dropped (the step runs again) rather than
// kept (the step would be skipped).

// forkGeneration is one old numbering of the fork's migrations. A store that
// holds the fork's telemetry_staged table and lacks upstream's first object
// in (base, max] (upstreamTable, or upstreamTable.upstreamColumn when a
// column is named) was written by that generation's builds when its records
// also have the generation's shape: a pre-ledger generation is known by a
// version record in (base, max], a ledgered one by its marker step record.
type forkGeneration struct {
	base int // last version both lineages shared
	max  int // highest version that generation's builds recorded
	// upstreamTable (and upstreamColumn) name upstream's first object in
	// (base, max]; a store holding it is upstream's, not the generation's.
	// Empty for the planner's generations, whose probe table alone decides.
	upstreamTable  string
	upstreamColumn string
	// marker is 0 for a pre-ledger generation. For a generation whose builds
	// kept the per-step ledger it is the fork step in (base, max] whose
	// record identifies the generation, whatever the version record says.
	// 213 is a number upstream retired (P-247), so no upstream release
	// records it; an unreleased upstream build that did has no
	// telemetry_staged table.
	marker int
	// next is the first step of the numbering that replaced a ledgered
	// generation. A store with a 'migration:<next>' record has been through
	// this reconcile and is never rewound again. It never changes, even when
	// the fork is renumbered again.
	next int
}

// forkGenerations is walked top-down; the ranges do not overlap.
var forkGenerations = []forkGeneration{
	{base: 147, max: 149, upstreamTable: "tool_installs"},                               // fork steps as 148/149
	{base: 164, max: 167, upstreamTable: "project_commits", upstreamColumn: "patch_fp"}, // fork steps as 165-167
	// fork steps as 212/213, ledgered. Upstream's 212 adds process_runs
	// columns with plain ALTERs, so a store that already holds them must not
	// run it again.
	{base: 211, max: 213, upstreamTable: "process_runs", upstreamColumn: "capture_class", marker: 213, next: 250},
	// fork steps as 250/251, ledgered. Upstream's 250 adds
	// sessions.authority_org_key with a plain ALTER, so a store that already
	// holds it must not run it again. Marker 250 is also upstream's record;
	// the telemetry_staged probe tells the lineages apart.
	{base: 249, max: 251, upstreamTable: "sessions", upstreamColumn: "authority_org_key", marker: 250, next: 262},
}

// forkTrackTransition moves the fork's steps from the last numbers the
// pre-track builds used (262/263, builds of 2026-11-25 to 2026-11-29) into
// the fork-owned track. It never changes: a store still on those records
// can turn up at any later upgrade.
var forkTrackTransition = forktrack.Transition{
	Base:  261,
	Moves: []forktrack.Move{{From: 262, To: 1}, {From: 263, To: 2}},
}

// upstreamCollisions are upstream's own steps at numbers the fork's
// pre-track builds once recorded (a generation's next, a transition source),
// each with the object it creates. A record at such a number on a store that
// holds the object is upstream's step, not the fork's: it neither shows that
// a store left an old generation nor moves to the fork track. Every
// generation next and transition source that upstream's lineage now uses
// needs a row here (TestUpstreamCollisionsHaveProbes).
var upstreamCollisions = []forktrack.UpstreamStep{
	{Number: 250, Table: "sessions", Column: "authority_org_key"},        // gen 3's next
	{Number: 262, Table: "cloud_relay_state"},                            // gen 4's next, transition source (upstream 1.45)
	{Number: 263, Table: "org_enrolment_grant", Column: "owner_managed"}, // transition source (upstream 1.48.1)
}

// forkProbeTable is the fork-only object every fork generation created: a
// store without it never ran the fork's steps.
const forkProbeTable = "telemetry_staged"

// plannerProbeTable is the table only the planner fork created (its first
// step, F004 here): every store a planner build migrated holds it, and no
// private build ever created it.
const plannerProbeTable = "briefing_snapshots"

// plannerForkGenerations are the planner fork's old numberings, walked
// top-down like forkGenerations; they never change (stores in the field carry
// those numbers). A ledgered generation's marker is a step the public
// upstream lineage does not carry: upstream retired 213, 214 and 216 at its
// own main merge (P-247), so on a store that also holds briefing_snapshots a
// 'migration:213' record is the planner's analysis_calls step; 249 is the
// planner's briefing_snapshots step of 2026-11-11 to 2026-11-25.
var plannerForkGenerations = []forkGeneration{
	{base: 77, max: 85},                           // planner steps as 078-085 (before 2026-10-17)
	{base: 163, max: 170},                         // planner steps as 164-170 (2026-10-17 to 2026-11-01)
	{base: 211, max: 218, marker: 213, next: 249}, // planner steps as 212-218 (2026-11-01 to 2026-11-11), ledgered
	{base: 248, max: 257, marker: 249, next: 262}, // planner steps as 249-257 (2026-11-11 to 2026-11-25), ledgered
}

// plannerForkTrackTransition moves the planner's steps from the last numbers
// its pre-track builds used (262-270, builds of 2026-11-25 to 2026-11-29)
// into the planner's own track numbering F001-F009, which plannerToUnified
// then renumbers. It never changes.
var plannerForkTrackTransition = forktrack.Transition{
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

// plannerRemapKey is the record upstream v1.49.2 (PLN-5) proposed a planner
// build write on the stores it moves off upstream's keys: an upstream build
// refuses a store that holds plannerProbeTable without it. The converged
// fork track is that move, so reconcileForkLineage writes it beside
// forkLineageKey and an upstream build opens a converged store.
const plannerRemapKey = "fork_migration_planner_remap"

// reconcileForkLineage repairs a store an older fork build migrated under
// upstream numbers, inside the caller's migration transaction, so a failure
// later in the batch rolls the repair back too, and puts it on the converged
// fork track. A store that already holds the lineage record is untouched.
// Otherwise the store says which fork wrote it (plannerProbeTable): a
// planner store takes the planner's repairs and has its fork records
// renumbered (reconcilePlannerLineage); any other store, a fresh or plain
// upstream one included, takes the private repairs (reconcilePrivateLineage).
// Then the lineage record is written.
//
// converge is false when the run does not carry this build's own fork track
// (isThisBuildsForkTrack: a test staging an older fork build, with its own
// track or none, or a plain upstream binary): such a run gets the old
// repairs only, as those builds did, and neither renumbers nor records the
// lineage.
func reconcileForkLineage(ctx context.Context, conn *sql.Conn, converge bool) error {
	var done int
	if err := conn.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schema_meta WHERE key = ?`, forkLineageKey,
	).Scan(&done); err != nil {
		return fmt.Errorf("db.reconcileForkLineage: probe lineage: %w", err)
	}
	if done > 0 {
		return nil
	}
	planner, err := objectExists(ctx, conn, plannerProbeTable, "")
	if err != nil {
		return fmt.Errorf("db.reconcileForkLineage: probe planner: %w", err)
	}
	if planner {
		err = reconcilePlannerLineage(ctx, conn, converge)
	} else {
		err = reconcilePrivateLineage(ctx, conn, converge)
	}
	if err != nil || !converge {
		return err
	}
	for _, k := range []string{forkLineageKey, plannerRemapKey} {
		if _, err := conn.ExecContext(ctx,
			`INSERT INTO schema_meta(key, value) VALUES (?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			k, forkLineageConverged,
		); err != nil {
			return fmt.Errorf("db.reconcileForkLineage: record lineage: %w", err)
		}
	}
	return nil
}

// forkLineagePending reports whether this build still has to reconcile the
// store's fork lineage (no forkLineageKey record yet), so runMigrations must
// not take its lock-free fast path: a store an older private or planner
// build wrote can carry records that make the plan read as complete. Any
// read error answers true (the locked path decides).
func forkLineagePending(ctx context.Context, db *sql.DB) bool {
	var n int
	if err := db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schema_meta WHERE key = ?`, forkLineageKey,
	).Scan(&n); err != nil {
		return true
	}
	return n == 0
}

// forkLineageKey records that a store is on the converged fork track
// (forkLineageConverged). It matches forktrack.LikePattern but not
// forktrack.KeyPrefix, so the track's record readers ignore it.
const forkLineageKey = "fork_migration_lineage"

// forkLineageConverged is forkLineageKey's value: the private and planner
// tracks as one, F001-F010.
const forkLineageConverged = "converged-2026-12-14"

// reconcilePrivateLineage is the private fork's repair: an old renumbered
// generation is rewound to its base, and the last one (262/263) is moved to
// the fork track. A store already on the fork track only loses records no
// private build wrote (privateTrackMax).
func reconcilePrivateLineage(ctx context.Context, conn *sql.Conn, converge bool) error {
	started, err := forkTrackStarted(ctx, conn)
	if err != nil {
		return err
	}
	if !started {
		ran, err := sqlitetrack.UpstreamRan(ctx, conn, upstreamCollisions)
		if err != nil {
			return fmt.Errorf("db.reconcileForkLineage: %w", err)
		}
		if err := reconcileOldGenerations(ctx, conn, forkGenerations, forkProbeTable, ran); err != nil {
			return err
		}
		if err := moveToForkTrack(ctx, conn, ran); err != nil {
			return err
		}
	}
	if !converge {
		return nil
	}
	return renumberForkRecords(ctx, conn, func(n int) (int, bool) { return n, n >= 1 && n <= privateTrackMax })
}

// privateTrackMax is the highest fork step a private build before the
// convergence recorded (F003). A higher record on a store without
// briefing_snapshots was written by a planner build over a private store,
// under the planner's numbering, so it is dropped and its step runs again.
const privateTrackMax = 3

// reconcilePlannerLineage is the planner fork's repair (its old generations
// and its 262-270 transition), then the renumbering of its records onto the
// converged track (plannerToUnified).
func reconcilePlannerLineage(ctx context.Context, conn *sql.Conn, converge bool) error {
	started, err := forkTrackStarted(ctx, conn)
	if err != nil {
		return err
	}
	if !started {
		ran, err := sqlitetrack.UpstreamRan(ctx, conn, upstreamCollisions)
		if err != nil {
			return fmt.Errorf("db.reconcileForkLineage: %w", err)
		}
		if err := reconcileOldGenerations(ctx, conn, plannerForkGenerations, plannerProbeTable, ran); err != nil {
			return err
		}
		// An upstream binary (v1.45.0 or later) that ran its own 262 on the
		// store left no fork step at 262-270: upstream would have skipped
		// its 262 over a fork record and never created cloud_relay_state.
		if !ran[262] {
			if err := sqlitetrack.Transition(ctx, conn, plannerForkTrackTransition, func(ctx context.Context, conn *sql.Conn) (bool, error) {
				return objectExists(ctx, conn, plannerProbeTable, "")
			}); err != nil {
				return err
			}
		}
	}
	if !converge {
		return nil
	}
	return renumberForkRecords(ctx, conn, func(n int) (int, bool) {
		to, ok := plannerToUnified[n]
		return to, ok
	})
}

// plannerToUnified maps the planner track's step numbers onto the converged
// track's: its F001-F007 (Briefing through the summaries index) are F004-F010
// here, its F008/F009 (the telemetry rail, the same SQL) are F001/F002.
var plannerToUnified = map[int]int{1: 4, 2: 5, 3: 6, 4: 7, 5: 8, 6: 9, 7: 10, 8: 1, 9: 2}

// renumberForkRecords rewrites every fork_migration:<n> record through
// remap: a record remap keeps moves to its new number with its value, and a
// record remap does not keep is dropped, so its step runs again (every
// track step is idempotent). All old records are deleted before any new one
// is written, so a chain such as 1->4, 4->7 never collides.
func renumberForkRecords(ctx context.Context, conn *sql.Conn, remap func(int) (int, bool)) error {
	records, err := sqlitetrack.Records(ctx, conn)
	if err != nil {
		return fmt.Errorf("db.reconcileForkLineage: %w", err)
	}
	next := map[int]string{}
	for n, v := range records {
		if to, ok := remap(n); ok {
			next[to] = v
		}
	}
	if mapsSame(records, next) {
		return nil
	}
	for n := range records {
		if _, err := conn.ExecContext(ctx, `DELETE FROM schema_meta WHERE key = ?`, forktrack.Key(n)); err != nil {
			return fmt.Errorf("db.reconcileForkLineage: forget fork step %d: %w", n, err)
		}
	}
	for n, v := range next {
		if _, err := conn.ExecContext(ctx,
			`INSERT INTO schema_meta(key, value) VALUES (?, ?)
			 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			forktrack.Key(n), v,
		); err != nil {
			return fmt.Errorf("db.reconcileForkLineage: record fork step %d: %w", n, err)
		}
	}
	return nil
}

func mapsSame(a, b map[int]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// reconcileOldGenerations rewinds a store written by one of gens to that
// generation's base. ran lists the collided numbers whose record is
// upstream's own step (upstreamCollisions); probe is the fork-only table
// every one of gens created (forkProbeTable, plannerProbeTable).
func reconcileOldGenerations(ctx context.Context, conn *sql.Conn, gens []forkGeneration, probe string, ran map[int]bool) error {
	var ledgered int
	if err := conn.QueryRowContext(ctx,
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
	for i, g := range gens {
		if (g.marker != 0) != (ledgered > 0) {
			continue
		}
		matches, err := g.wrote(ctx, conn, applied, movedKeys(gens, i, ran))
		if err != nil {
			return err
		}
		if !matches {
			continue
		}
		fork, err := objectExists(ctx, conn, probe, "")
		if err != nil {
			return fmt.Errorf("db.reconcileForkLineage: probe: %w", err)
		}
		upstream := false
		if g.upstreamTable != "" {
			if upstream, err = objectExists(ctx, conn, g.upstreamTable, g.upstreamColumn); err != nil {
				return fmt.Errorf("db.reconcileForkLineage: probe: %w", err)
			}
		}
		if !fork || upstream {
			return nil // an upstream store in this range: nothing to reconcile
		}
		return g.rewind(ctx, conn, applied)
	}
	return nil
}

// wrote reports whether the store's records have the shape g's builds left:
// a version record in (base, max] for a pre-ledger generation, the marker
// step record without any of moved (the fork's records of a later
// numbering, movedKeys) for a ledgered one.
func (g forkGeneration) wrote(ctx context.Context, conn *sql.Conn, applied int, moved []string) (bool, error) {
	if g.marker == 0 {
		return applied > g.base && applied <= g.max, nil
	}
	var marker int
	if err := conn.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schema_meta WHERE key = ?`, migplan.StepKey(g.marker),
	).Scan(&marker); err != nil {
		return false, fmt.Errorf("db.reconcileForkLineage: probe marker: %w", err)
	}
	if marker == 0 {
		return false, nil
	}
	for _, k := range moved {
		var n int
		if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_meta WHERE key = ?`, k).Scan(&n); err != nil {
			return false, fmt.Errorf("db.reconcileForkLineage: probe %s: %w", k, err)
		}
		if n > 0 {
			return false, nil
		}
	}
	return true, nil
}

// movedKeys are the records that show a store has left the ledgered
// generation at index i of gens: its own next and the next of every later ledgered
// generation (a later fork build's reconcile re-ran upstream's step at an
// earlier next, so that record alone can be upstream's), each only while it
// is the fork's record, not upstream's own step at that number (ran).
func movedKeys(gens []forkGeneration, i int, ran map[int]bool) []string {
	var out []string
	for _, g := range gens[i:] {
		if g.marker != 0 && !ran[g.next] {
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
			if _, err := conn.ExecContext(ctx,
				`DELETE FROM schema_meta WHERE key = ?`, migplan.StepKey(v),
			); err != nil {
				return fmt.Errorf("db.reconcileForkLineage: forget step %d: %w", v, err)
			}
		}
		if applied > g.max {
			return nil
		}
	}
	if _, err := conn.ExecContext(ctx,
		`UPDATE schema_meta SET value = ? WHERE key = 'version'`, strconv.Itoa(g.base),
	); err != nil {
		return fmt.Errorf("db.reconcileForkLineage: rewind: %w", err)
	}
	return nil
}

// objectExists reports whether table exists, or, when column is named,
// whether table has that column.
func objectExists(ctx context.Context, conn *sql.Conn, table, column string) (bool, error) {
	var n int
	var err error
	if column == "" {
		err = conn.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&n)
	} else {
		err = conn.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n)
	}
	return n > 0, err
}

// moveToForkTrack is the transition (forktrack.Transition): on a ledgered
// store that holds the fork's telemetry_staged table and records 262/263 in
// upstream's lineage, it deletes those records, records the same steps as
// fork-track F001/F002 (nothing runs again) and rewinds the version record
// to 261 when it still sits at 262 or 263.
//
// A source upstream ran itself (ran, upstreamCollisions) is upstream's record
// and stays.
func moveToForkTrack(ctx context.Context, conn *sql.Conn, ran map[int]bool) error {
	return sqlitetrack.Transition(ctx, conn, forkTrackTransition.Without(ran), func(ctx context.Context, conn *sql.Conn) (bool, error) {
		return objectExists(ctx, conn, forkProbeTable, "")
	})
}

// forkTrackStarted reports whether the store is already on the fork track.
func forkTrackStarted(ctx context.Context, conn *sql.Conn) (bool, error) {
	ok, err := sqlitetrack.Started(ctx, conn)
	if err != nil {
		return false, fmt.Errorf("db.reconcileForkLineage: %w", err)
	}
	return ok, nil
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

// isThisBuildsForkTrack reports whether track is the embedded converged
// track (forkmigrations.Files), not a test's stand-in for another build's.
func isThisBuildsForkTrack(track fs.FS) bool {
	f, ok := track.(embed.FS)
	return ok && f == forkmigrations.Files
}

// forkTrackPending reports whether the fork track has a step without a
// record on db; any read error reports pending.
func forkTrackPending(ctx context.Context, db *sql.DB, track fs.FS) bool {
	return sqlitetrack.Pending(ctx, db, track)
}

// forkStepRan, when set by a test, sees every fork-track step this build
// executes (nil in production).
var forkStepRan func(file string)

// applyForkTrack runs every fork-track step without a record, ascending,
// inside the caller's migration transaction, after upstream's steps, and
// records each as fork_migration:<n> = applied. A step's declared tolerance
// (+observer:tolerate-error) is honoured only for the files forkTolerances
// lists (execForkStep); any other step replays over columns an older fork
// build already added (dropExistingAddColumns).
func applyForkTrack(ctx context.Context, conn *sql.Conn, track fs.FS) error {
	if err := sqlitetrack.Apply(ctx, conn, track, func(file, body string) error {
		sqlText := body
		if migrationTolerance(body) == "" {
			// A step that declares a tolerance keeps it, so the tolerated
			// collision is still recorded (migration_tolerated:<file>).
			var err error
			if sqlText, err = dropExistingAddColumns(ctx, conn, body); err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
		}
		if forkStepRan != nil {
			forkStepRan(file)
		}
		return execForkStep(ctx, conn, file, sqlText)
	}); err != nil {
		return fmt.Errorf("db.runMigrations: %w", err)
	}
	return nil
}

var addColumnRE = regexp.MustCompile(`(?im)^\s*ALTER\s+TABLE\s+(\w+)\s+ADD\s+COLUMN\s+(\w+)[^;]*;\s*$`)

// dropExistingAddColumns comments out each single-line `ALTER TABLE t ADD
// COLUMN c ...;` statement whose column already exists, so a fork step
// replayed on a store an older fork build already migrated does not fail
// with "duplicate column name". SQLite has no ADD COLUMN IF NOT EXISTS.
// Applied only to the fork track's steps; upstream migrations run unchanged.
func dropExistingAddColumns(ctx context.Context, conn *sql.Conn, sqlText string) (string, error) {
	var firstErr error
	out := addColumnRE.ReplaceAllStringFunc(sqlText, func(stmt string) string {
		m := addColumnRE.FindStringSubmatch(stmt)
		exists, err := objectExists(ctx, conn, m[1], m[2])
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("db.columnExists %s.%s: %w", m[1], m[2], err)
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
