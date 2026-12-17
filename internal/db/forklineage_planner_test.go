package db

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/marmutapp/superbased-observer/internal/db/forkmigrations"
	"github.com/marmutapp/superbased-observer/internal/db/migrations"
	"github.com/marmutapp/superbased-observer/internal/migplan"
	"github.com/marmutapp/superbased-observer/internal/migplan/forktrack"
	"github.com/marmutapp/superbased-observer/internal/migplan/sqliteledger/ledgertest"
)

// The observer_planner fork's stores on the converged track
// (forklineage.go, 2026-12-14): its old generations, its 262-270
// transition and its own track numbering, each brought onto F001-F010.
// Ported from the planner's forklineage_test.go and forktrack_test.go
// (planner commits 35d6635e4a and later).

// assertPlannerForkTrackApplied checks every converged fork-track step is
// recorded applied.
func assertPlannerForkTrackApplied(t *testing.T, d *sql.DB) {
	t.Helper()
	meta := ledgertest.Meta(t, d)
	for n := 1; n <= len(forkTrackFiles); n++ {
		if got := meta[forktrack.Key(n)]; got != forktrack.RecordApplied {
			t.Errorf("fork step %d record = %q, want applied", n, got)
		}
	}
}

// plannerUpstreamLineage is upstream's lineage through 261 (what the
// pre-track fork builds carried, no fork step), plus a synthetic later
// upstream release's own 262-271 when later is set (each a plain CREATE TABLE,
// so running one twice fails). This build's real upstream 262 onward (v1.45.0
// and later) is left out: the synthetic steps stand in for it here, and
// TestForkTrackTransitionOnDeployedStore runs the real lineage.
func plannerUpstreamLineage(t *testing.T, later bool) fstest.MapFS {
	t.Helper()
	out := fstest.MapFS{}
	entries, err := readMigrationEntries()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.version > plannerForkTrackTransition.Base {
			continue
		}
		b, err := fs.ReadFile(migrations.Files, e.filename)
		if err != nil {
			t.Fatal(err)
		}
		out[e.filename] = &fstest.MapFile{Data: b}
	}
	if later {
		for v := 262; v <= 271; v++ {
			out[fmt.Sprintf("%d_upstream_later.sql", v)] = &fstest.MapFile{Data: []byte(fmt.Sprintf("CREATE TABLE upstream_later_%d (id INTEGER PRIMARY KEY);\n", v))}
		}
	}
	return out
}

// stagePlannerPreTrackStore stages what the 2026-11-25 to 2026-11-29 fork
// builds left: upstream through 261, the fork's steps recorded as 262-270.
func stagePlannerPreTrackStore(t *testing.T) *sql.DB {
	t.Helper()
	lineage := plannerUpstreamLineage(t, false)
	for i, name := range plannerOrderFiles {
		b, err := fs.ReadFile(forkmigrations.Files, name)
		if err != nil {
			t.Fatal(err)
		}
		lineage[fmt.Sprintf("%d%s", 262+i, name[4:])] = &fstest.MapFile{Data: b}
	}
	d := ledgertest.OpenRaw(t)
	if err := runMigrationsTracks(context.Background(), d, defaultMigrationLockWait, lineage, lateSteps, nil); err != nil {
		t.Fatalf("pre-track fork build: %v", err)
	}
	meta := ledgertest.Meta(t, d)
	if meta[migplan.VersionKey] != "270" || meta[migplan.StepKey(262)] != migplan.RecordApplied {
		t.Fatalf("staged: version %q, 262 %q", meta[migplan.VersionKey], meta[migplan.StepKey(262)])
	}
	return d
}

func plannerSchema(t *testing.T, d *sql.DB) string {
	t.Helper()
	rows, err := d.Query(`SELECT type, name, tbl_name, COALESCE(sql, '') FROM sqlite_master WHERE name NOT LIKE 'sqlite_%' ORDER BY type, name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var typ, name, tbl, text string
		if err := rows.Scan(&typ, &name, &tbl, &text); err != nil {
			t.Fatal(err)
		}
		b.WriteString(typ + " " + name + " " + tbl + "\n" + text + "\n")
	}
	return b.String()
}

// plannerSchemaObjects is plannerSchema keyed by "type name".
func plannerSchemaObjects(t *testing.T, d *sql.DB) map[string]string {
	t.Helper()
	rows, err := d.Query(`SELECT type, name, tbl_name, COALESCE(sql, '') FROM sqlite_master WHERE name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var typ, name, tbl, text string
		if err := rows.Scan(&typ, &name, &tbl, &text); err != nil {
			t.Fatal(err)
		}
		out[typ+" "+name] = tbl + "\n" + text
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func plannerTableExists(t *testing.T, d *sql.DB, name string) bool {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

// plannerOrderFiles are the converged track's files in the planner track's
// order: the planner's F001-F009 were these steps (plannerToUnified).
var plannerOrderFiles = []string{
	"F004_briefing_snapshots.sql",
	"F005_analysis_calls.sql",
	"F006_turn_kind.sql",
	"F007_license_usage.sql",
	"F008_dispatch_benefit.sql",
	"F009_cross_provider.sql",
	"F010_session_summaries_fts.sql",
	"F001_telemetry_staging.sql",
	"F002_telemetry_staged_dedup.sql",
}

// plannerTrackFS is the planner fork's own track as a planner build embedded
// it: its first n steps, numbered F001-F00n in the planner's order.
func plannerTrackFS(t *testing.T, n int) fstest.MapFS {
	t.Helper()
	out := fstest.MapFS{}
	for i, name := range plannerOrderFiles[:n] {
		b, err := fs.ReadFile(forkmigrations.Files, name)
		if err != nil {
			t.Fatal(err)
		}
		// The planner numbered the telemetry dedup step F009, a name
		// forkTolerances does not list; its declared tolerance is dropped
		// here and the runner's dropExistingAddColumns replays it instead
		// (the same end state the planner's runner reached).
		b = []byte(strings.ReplaceAll(string(b), toleranceDirectivePrefix, "-- (tolerance as the planner declared it):"))
		out[fmt.Sprintf("F%03d%s", i+1, name[4:])] = &fstest.MapFile{Data: b}
	}
	return out
}

// privateTrackFS is a private build's track before the convergence: its
// first n steps (F001-F003).
func privateTrackFS(t *testing.T, n int) fstest.MapFS {
	t.Helper()
	out := fstest.MapFS{}
	for _, name := range forkTrackFiles[:n] {
		b, err := fs.ReadFile(forkmigrations.Files, name)
		if err != nil {
			t.Fatal(err)
		}
		out[name] = &fstest.MapFile{Data: b}
	}
	return out
}

// assertConverged checks the store carries the converged-lineage record.
func assertConverged(t *testing.T, d *sql.DB) {
	t.Helper()
	meta := ledgertest.Meta(t, d)
	if got := meta[forkLineageKey]; got != forkLineageConverged {
		t.Errorf("lineage record = %q, want %q", got, forkLineageConverged)
	}
	// The record upstream v1.49.2 opens a planner-shaped store on (PLN-5).
	if got := meta[plannerRemapKey]; got != forkLineageConverged {
		t.Errorf("planner remap record = %q, want %q", got, forkLineageConverged)
	}
}

// TestForkTrackConverges is the convergence table: a store on either fork's
// track (whole or partial), a fresh store, a private store a planner build
// later ran its track on, and a converged store all end with every
// converged step recorded applied, running exactly the steps the store did
// not have (or, where the records cannot be trusted, an idempotent replay).
func TestForkTrackConverges(t *testing.T) {
	ctx := context.Background()
	build := func(t *testing.T, d *sql.DB, track fs.FS) {
		t.Helper()
		if err := runMigrationsTracks(ctx, d, defaultMigrationLockWait, migrations.Files, lateSteps, track); err != nil {
			t.Fatalf("staging build: %v", err)
		}
	}
	for _, tc := range []struct {
		name  string
		stage func(t *testing.T, d *sql.DB)
		// wantRan are the converged steps this build runs on the store.
		wantRan []string
		// sameAsFresh: the schema equals a fresh store's. A store whose
		// columns a planner build added in another order cannot.
		sameAsFresh bool
	}{
		{name: "fresh", stage: func(*testing.T, *sql.DB) {}, wantRan: forkTrackFiles, sameAsFresh: true},
		{
			name: "planner track, whole", stage: func(t *testing.T, d *sql.DB) { build(t, d, plannerTrackFS(t, 9)) },
			wantRan: []string{"F003_org_sandhold_policy.sql"}, sameAsFresh: true,
		},
		{
			name: "planner track before the telemetry rail", stage: func(t *testing.T, d *sql.DB) { build(t, d, plannerTrackFS(t, 7)) },
			wantRan: []string{"F001_telemetry_staging.sql", "F002_telemetry_staged_dedup.sql", "F003_org_sandhold_policy.sql"}, sameAsFresh: true,
		},
		{
			name: "private track, whole", stage: func(t *testing.T, d *sql.DB) { build(t, d, privateTrackFS(t, 3)) },
			wantRan: plannerTrackFiles, sameAsFresh: true,
		},
		{
			name: "private track before F003", stage: func(t *testing.T, d *sql.DB) { build(t, d, privateTrackFS(t, 2)) },
			wantRan: append([]string{"F003_org_sandhold_policy.sql"}, plannerTrackFiles...), sameAsFresh: true,
		},
		{name: "private store, then a planner build", stage: func(t *testing.T, d *sql.DB) {
			build(t, d, privateTrackFS(t, 3))
			// The planner build reads the private F001-F003 records as its
			// own briefing/analysis/turn-kind steps and runs its F004-F009.
			build(t, d, plannerTrackFS(t, 9))
			if plannerTableExists(t, d, plannerProbeTable) {
				t.Fatal("staging: the planner build should have skipped its F001")
			}
		}, wantRan: plannerTrackFiles},
		{name: "converged", stage: func(t *testing.T, d *sql.DB) { build(t, d, forkmigrations.Files) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := ledgertest.OpenRaw(t)
			tc.stage(t, d)
			var ran []string
			forkStepRan = func(file string) { ran = append(ran, file) }
			t.Cleanup(func() { forkStepRan = nil })
			if err := runMigrations(ctx, d); err != nil {
				t.Fatalf("runMigrations: %v", err)
			}
			forkStepRan = nil
			if strings.Join(ran, ",") != strings.Join(tc.wantRan, ",") {
				t.Errorf("fork steps run = %v\nwant %v", ran, tc.wantRan)
			}
			assertPlannerForkTrackApplied(t, d)
			assertConverged(t, d)
			for _, tbl := range []string{plannerProbeTable, forkProbeTable, "org_sandhold_policy", "license_usage", "session_summaries_fts"} {
				if !plannerTableExists(t, d, tbl) {
					t.Errorf("table %s missing", tbl)
				}
			}
			for _, c := range [][2]string{{"api_turns", "turn_kind"}, {"api_turns", "translated"}, {"router_decisions", "realized_delta_usd"}, {"telemetry_staged", "dedup_key"}} {
				if ok, err := columnPresent(ctx, d, c[0], c[1]); err != nil || !ok {
					t.Errorf("column %s.%s missing (err=%v)", c[0], c[1], err)
				}
			}
			if tc.sameAsFresh {
				fresh := ledgertest.OpenRaw(t)
				if err := runMigrations(ctx, fresh); err != nil {
					t.Fatal(err)
				}
				if got, want := plannerSchema(t, d), plannerSchema(t, fresh); got != want {
					t.Errorf("schema differs from a fresh store's:\ngot  %s\nwant %s", got, want)
				}
			}
			meta := ledgertest.Meta(t, d)
			if plan, err := PlanMigrations(ctx, d); err != nil || !plan.Noop() || forkTrackPending(ctx, d, forkmigrations.Files) {
				t.Errorf("plan after convergence = %+v (%v), want a no-op", plan, err)
			}
			if err := runMigrations(ctx, d); err != nil {
				t.Fatal(err)
			}
			if after := ledgertest.Meta(t, d); !mapsEqual(meta, after) {
				t.Errorf("second run changed schema_meta:\nbefore %v\nafter  %v", meta, after)
			}
		})
	}
}

// TestPlannerToUnifiedPinned pins the renumbering: the planner's F001-F009
// map one to one onto the converged track, never onto F003 (which no planner
// build had), and each planner number lands on the step plannerOrderFiles
// names for it.
func TestPlannerToUnifiedPinned(t *testing.T) {
	steps, err := forktrack.Steps(forkmigrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	byNumber := map[int]string{}
	for _, s := range steps {
		byNumber[s.Number] = s.File
	}
	seen := map[int]bool{}
	for from := 1; from <= len(plannerOrderFiles); from++ {
		to, ok := plannerToUnified[from]
		if !ok {
			t.Fatalf("planner step %d has no converged number", from)
		}
		if seen[to] || to == 3 {
			t.Errorf("planner step %d maps onto %d twice or onto F003", from, to)
		}
		seen[to] = true
		if byNumber[to] != plannerOrderFiles[from-1] {
			t.Errorf("planner step %d -> F%03d = %s, want %s", from, to, byNumber[to], plannerOrderFiles[from-1])
		}
	}
	if len(plannerToUnified) != len(plannerOrderFiles) {
		t.Errorf("plannerToUnified has %d rows, want %d", len(plannerToUnified), len(plannerOrderFiles))
	}
	if plannerForkTrackTransition.Base != 261 || len(plannerForkTrackTransition.Moves) != 9 {
		t.Errorf("plannerForkTrackTransition changed: %+v", plannerForkTrackTransition)
	}
	for i, mv := range plannerForkTrackTransition.Moves {
		if mv.From != 262+i || mv.To != i+1 {
			t.Errorf("move %d = %+v", i, mv)
		}
	}
}

// TestPlannerLineageStoreReconciles builds a store the way each old
// observer_planner generation left it: upstream migrations through the
// generation's base, then the fork's own migrations recorded up to its max.
// A pre-ledger generation leaves only the 'version' record; a ledgered one
// (marker set) also leaves the horizon and one applied record per step. It
// proves the current runner brings it to the latest version: upstream's
// same-numbered steps apply (the old watermark, or the fork's step records,
// skipped them), and the fork's renumbered migrations replay over columns
// and rows that already exist without failing or duplicating.
func TestPlannerLineageStoreReconciles(t *testing.T) {
	type shape struct {
		forkGeneration
		// upstreamRanTo is the highest upstream step an upstream binary ran
		// on the store after the fork build (0: none did). Only a ledgered
		// store can be in this state.
		upstreamRanTo int
	}
	all, err := readMigrationEntries()
	if err != nil {
		t.Fatalf("readMigrationEntries: %v", err)
	}
	upstreamHead := 0 // upstream's highest step (v1.43.1: 261)
	for _, e := range all {
		upstreamHead = max(upstreamHead, e.version)
	}
	var shapes []shape
	for _, g := range plannerForkGenerations {
		shapes = append(shapes, shape{forkGeneration: g})
		if g.marker != 0 {
			for _, to := range []int{248, upstreamHead} {
				if to > g.max {
					shapes = append(shapes, shape{forkGeneration: g, upstreamRanTo: to})
				}
			}
		}
	}
	for _, g := range shapes {
		name := strconv.Itoa(g.base+1) + "-" + strconv.Itoa(g.max)
		if g.upstreamRanTo > 0 {
			name += "-then-upstream-" + strconv.Itoa(g.upstreamRanTo)
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "fork.db")
			dsn := "file:" + path + "?_pragma=busy_timeout(30000)&_pragma=foreign_keys(1)&_txlock=immediate"
			database, err := sql.Open("sqlite", dsn)
			if err != nil {
				t.Fatalf("sql.Open: %v", err)
			}
			defer database.Close()

			entries, err := readMigrationEntries()
			if err != nil {
				t.Fatalf("readMigrationEntries: %v", err)
			}
			exec := func(sqlText string) {
				t.Helper()
				if _, err := database.ExecContext(ctx, sqlText); err != nil {
					t.Fatalf("exec: %v", err)
				}
			}
			run := func(e migrationEntry) {
				t.Helper()
				body, err := fs.ReadFile(migrations.Files, e.filename)
				if err != nil {
					t.Fatal(err)
				}
				exec(string(body))
			}
			exec(`CREATE TABLE IF NOT EXISTS schema_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`)
			var latest int
			for _, e := range entries {
				latest = e.version
				if e.version <= g.base {
					run(e)
				}
			}
			// The old build ran the fork's own migrations under (base, max].
			for _, name := range plannerOrderFiles {
				body, err := fs.ReadFile(forkmigrations.Files, name)
				if err != nil {
					t.Fatal(err)
				}
				exec(string(body))
			}
			recorded := g.max
			record := func(version int) {
				t.Helper()
				exec(`INSERT INTO schema_meta(key, value) VALUES ('` + migplan.StepKey(version) + `', '` + migplan.RecordApplied + `')`)
			}
			if g.marker != 0 {
				// The generation's builds kept the ledger: a horizon, and an
				// applied record for every step they ran, the fork's own
				// under (base, max].
				exec(`INSERT INTO schema_meta(key, value) VALUES ('` + migplan.HorizonKey + `', '0')`)
				for _, e := range entries {
					if e.version <= g.base {
						record(e.version)
					}
				}
				for v := g.base + 1; v <= g.max; v++ {
					record(v)
				}
				// An upstream binary run on the store since then read the
				// fork's records as its own steps, skipped those, and ran and
				// recorded everything above them (never a fork step: no
				// upstream build carries one).
				for _, e := range entries {
					if e.version > g.max && e.version <= g.upstreamRanTo {
						run(e)
						record(e.version)
						recorded = e.version
					}
				}
			}
			exec(`INSERT INTO schema_meta(key, value) VALUES ('version', '` + strconv.Itoa(recorded) + `') ON CONFLICT(key) DO UPDATE SET value = excluded.value`)

			if err := runMigrations(ctx, database); err != nil {
				t.Fatalf("runMigrations on a fork-lineage store: %v", err)
			}
			v, err := currentVersion(ctx, database)
			if err != nil {
				t.Fatal(err)
			}
			if v != latest {
				t.Fatalf("version = %d, want %d", v, latest)
			}
			// Upstream's 081/082, 166, 169, 177, 212, 251 and 259 (each
			// skipped by an old watermark or a fork step record) are present,
			// beside the fork's own tables.
			for _, table := range []string{
				"org_policy_resource_state", "org_enrolment_grant", "project_remotes", "pull_requests", "sec_findings",
				"process_rollups", "process_capture_stats",
				"local_session_holds", "settings_proposals",
				"briefing_snapshots", "analysis_calls", "license_usage", "telemetry_staged",
			} {
				var n int
				if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&n); err != nil || n != 1 {
					t.Errorf("table %s missing after reconcile (n=%d, err=%v)", table, n, err)
				}
			}
			// Upstream's 080, 212, 215, 250, 253, 254 and 261 columns and the
			// fork's turn_kind, dispatch-benefit and telemetry dedup columns
			// all exist.
			for _, c := range [][2]string{
				{"session_annotations", "rating"},
				{"process_runs", "capture_class"},
				{"codeintel_nodes", "complexity"},
				{"sessions", "authority_org_key"},
				{"guard_events", "project_root"},
				{"cloud_sync_last", "budget_unit"},
				{"org_enrolment", "owner_managed"},
				{"api_turns", "turn_kind"},
				{"router_decisions", "realized_delta_usd"},
				{"telemetry_staged", "dedup_key"},
			} {
				var n int
				if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, c[0], c[1]).Scan(&n); err != nil || n != 1 {
					t.Errorf("column %s.%s missing after reconcile", c[0], c[1])
				}
			}
			// Upstream's 218 unique key exists.
			var idx int
			if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_guard_approvals_key'`).Scan(&idx); err != nil || idx != 1 {
				t.Errorf("index idx_guard_approvals_key missing after reconcile (n=%d, err=%v)", idx, err)
			}
			// Every embedded step is recorded, and no record is left under a
			// number the lineage does not carry (the fork's old 213, 214, 216).
			var records int
			if err := database.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_meta WHERE key LIKE 'migration:%'`).Scan(&records); err != nil || records != len(entries) {
				t.Errorf("step records = %d, want %d (err=%v)", records, len(entries), err)
			}
			assertPlannerForkTrackApplied(t, database)
			assertConverged(t, database)
			// A second open is a no-op: nothing left to plan, and the
			// reconcile does not fire again.
			plan, err := PlanMigrations(ctx, database)
			if err != nil || !plan.Noop() {
				t.Fatalf("plan after reconcile = %+v (err=%v), want a no-op", plan, err)
			}
			if err := runMigrations(ctx, database); err != nil {
				t.Fatalf("second runMigrations: %v", err)
			}
		})
	}
}

// TestPlannerReconciledStoreIsNotRewoundAgain pins the ledgered generations'
// markers: a store this build migrated has briefing_snapshots (the fork's
// F001) and fork-track records, and its upstream 212-218 and 250-256 records
// must stay.
func TestPlannerReconciledStoreIsNotRewoundAgain(t *testing.T) {
	ctx := context.Background()
	database, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "fresh.db")+"?_pragma=busy_timeout(30000)&_txlock=immediate")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := runMigrations(ctx, database); err != nil {
		t.Fatalf("runMigrations on a fresh store: %v", err)
	}
	conn, err := database.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// Without the lineage record the store reads as a planner one (it holds
	// briefing_snapshots), so the planner repairs and the renumbering run
	// over a store already on the converged numbering: forget it each time.
	forget := func() {
		t.Helper()
		if _, err := conn.ExecContext(ctx, `DELETE FROM schema_meta WHERE key = ?`, forkLineageKey); err != nil {
			t.Fatal(err)
		}
	}
	forget()
	if err := reconcileForkLineage(ctx, conn, false); err != nil {
		t.Fatalf("reconcileForkLineage: %v", err)
	}
	for _, v := range []int{212, 215, 217, 218} {
		var got string
		if err := conn.QueryRowContext(ctx, `SELECT value FROM schema_meta WHERE key = ?`, migplan.StepKey(v)).Scan(&got); err != nil || got != migplan.RecordApplied {
			t.Errorf("step %d record = %q (err=%v) after reconcile on a current store, want applied", v, got, err)
		}
	}
	var marker int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_meta WHERE key = ?`, migplan.StepKey(213)).Scan(&marker); err != nil || marker != 0 {
		t.Errorf("a current store holds a migration:213 record (n=%d, err=%v); the ledgered generation's marker must be a number the lineage never records", marker, err)
	}

	// An unreleased upstream build left orphan 213, 214 and 216 records
	// (TestMergeMainLedgerShapes). Once this build has migrated such a store
	// it holds briefing_snapshots as well, and must still be left alone:
	// upstream's 212 cannot run twice.
	for _, v := range []int{213, 214, 216} {
		if _, err := conn.ExecContext(ctx, `INSERT INTO schema_meta(key, value) VALUES (?, ?)`, migplan.StepKey(v), migplan.RecordApplied); err != nil {
			t.Fatal(err)
		}
	}
	forget()
	if err := reconcileForkLineage(ctx, conn, false); err != nil {
		t.Fatalf("reconcileForkLineage with orphan records: %v", err)
	}
	var kept int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_meta WHERE key IN (?, ?, ?, ?, ?)`,
		migplan.StepKey(212), migplan.StepKey(213), migplan.StepKey(215), migplan.StepKey(217), migplan.StepKey(218)).Scan(&kept); err != nil || kept != 5 {
		t.Errorf("records kept = %d of 5 (err=%v): a migrated store with upstream's orphan records was rewound", kept, err)
	}

	// Upstream reserves 249 for a line not merged yet. Should it ship a 249,
	// a store this build migrated records it beside its 262, and the fourth
	// generation (marker 249) must leave upstream's 250-256 records alone.
	if _, err := conn.ExecContext(ctx, `INSERT INTO schema_meta(key, value) VALUES (?, ?)`, migplan.StepKey(249), migplan.RecordApplied); err != nil {
		t.Fatal(err)
	}
	forget()
	if err := reconcileForkLineage(ctx, conn, false); err != nil {
		t.Fatalf("reconcileForkLineage with an upstream 249 record: %v", err)
	}
	for _, v := range []int{249, 250, 251, 253, 254, 255, 256} {
		var got string
		if err := conn.QueryRowContext(ctx, `SELECT value FROM schema_meta WHERE key = ?`, migplan.StepKey(v)).Scan(&got); err != nil || got != migplan.RecordApplied {
			t.Errorf("step %d record = %q (err=%v) after reconcile on a current store with a 249 record, want applied", v, got, err)
		}
	}
}

// TestPlannerUpstreamStoreInForkRangeIsNotRewound pins the probe: an upstream-
// lineage store at a version inside a fork generation's range has no
// briefing_snapshots table and must keep its version record.
func TestPlannerUpstreamStoreInForkRangeIsNotRewound(t *testing.T) {
	for _, version := range []int{82, 168} {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			ctx := context.Background()
			database, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "up.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			if _, err := database.ExecContext(ctx, `CREATE TABLE schema_meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
				t.Fatal(err)
			}
			if _, err := database.ExecContext(ctx, `INSERT INTO schema_meta(key, value) VALUES ('version', ?)`, strconv.Itoa(version)); err != nil {
				t.Fatal(err)
			}
			conn, err := database.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if err := reconcileForkLineage(ctx, conn, true); err != nil {
				t.Fatalf("reconcileForkLineage: %v", err)
			}
			var got string
			if err := conn.QueryRowContext(ctx, `SELECT value FROM schema_meta WHERE key = 'version'`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != strconv.Itoa(version) {
				t.Fatalf("version record = %s after reconcile on an upstream store, want %d", got, version)
			}
		})
	}
}

// TestPlannerForkGenerationsPinned pins every old numbering of the fork's steps that
// a store in the field may carry: dropping a row would leave that store with
// upstream's same-numbered steps skipped, and TestPlannerLineageStoreReconciles
// builds its shapes from the table, so it would not notice.
func TestPlannerForkGenerationsPinned(t *testing.T) {
	want := []forkGeneration{
		{base: 77, max: 85},
		{base: 163, max: 170},
		{base: 211, max: 218, marker: 213, next: 249},
		{base: 248, max: 257, marker: 249, next: 262},
	}
	if len(plannerForkGenerations) != len(want) {
		t.Fatalf("plannerForkGenerations has %d rows, want %d: %+v", len(plannerForkGenerations), len(want), plannerForkGenerations)
	}
	for i, g := range want {
		if plannerForkGenerations[i] != g {
			t.Errorf("plannerForkGenerations[%d] = %+v, want %+v", i, plannerForkGenerations[i], g)
		}
	}
	// The transition starts at the last generation's next.
	if last := want[len(want)-1]; plannerForkTrackTransition.Moves[0].From != last.next {
		t.Errorf("plannerForkTrackTransition starts at %d, want %d (the last generation's next)", plannerForkTrackTransition.Moves[0].From, last.next)
	}
}

// TestPlannerTrackTransitionOnDeployedStore: the 262-270 records move to
// the planner's F001-F009 and on to the converged F004-F010 and F001/F002
// without any of those steps running again (only F003, which no planner
// build had, runs), upstream's own
// steps from 262 on (this build's lineage) then run once, every object the
// store had is unchanged, the schema equals a fresh store's, and the store
// settles.
func TestPlannerTrackTransitionOnDeployedStore(t *testing.T) {
	ctx := context.Background()
	d := stagePlannerPreTrackStore(t)
	before := plannerSchemaObjects(t, d)
	entries, err := readMigrationEntries()
	if err != nil {
		t.Fatal(err)
	}
	upstreamOwn := map[int]bool{}
	head := 0
	for _, e := range entries {
		head = max(head, e.version)
		if e.version > plannerForkTrackTransition.Base {
			upstreamOwn[e.version] = true
		}
	}
	var ran []string
	forkStepRan = func(file string) { ran = append(ran, file) }
	t.Cleanup(func() { forkStepRan = nil })
	if err := runMigrations(ctx, d); err != nil {
		t.Fatalf("runMigrations: %v", err)
	}
	if strings.Join(ran, ",") != "F003_org_sandhold_policy.sql" {
		t.Errorf("fork steps run = %v, want only F003 (the rest the store had)", ran)
	}
	meta := ledgertest.Meta(t, d)
	for v := 262; v <= 270; v++ {
		got, ok := meta[migplan.StepKey(v)]
		if upstreamOwn[v] {
			// upstream's own step at this number (262_cloud_relay_state,
			// v1.45.0) ran after the transition freed the number.
			if got != migplan.RecordApplied {
				t.Errorf("upstream's own %d record = %q, want applied", v, got)
			}
			continue
		}
		if ok {
			t.Errorf("record %d survived (%q)", v, got)
		}
	}
	if !plannerTableExists(t, d, "cloud_relay_state") {
		t.Errorf("upstream's 262 did not run after the transition")
	}
	assertPlannerForkTrackApplied(t, d)
	assertConverged(t, d)
	if meta[migplan.VersionKey] != strconv.Itoa(head) || !strings.HasPrefix(meta[forktrack.TransitionKey], "262->F001,") {
		t.Errorf("version %q (want %d), marker %q", meta[migplan.VersionKey], head, meta[forktrack.TransitionKey])
	}
	after := plannerSchemaObjects(t, d)
	// Objects upstream's own steps after the base change on purpose (they
	// run after the transition): 263 (v1.48.1) adds
	// org_enrolment_grant.owner_managed.
	upstreamAltered := map[string]string{"table org_enrolment_grant": "owner_managed"}
	for name, text := range before {
		if col, ok := upstreamAltered[name]; ok {
			if !strings.Contains(after[name], col) {
				t.Errorf("upstream's step did not change %s (want column %s)", name, col)
			}
			continue
		}
		if after[name] != text {
			t.Errorf("transition changed %s", name)
		}
	}
	fresh := ledgertest.OpenRaw(t)
	if err := runMigrations(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	if got, want := plannerSchema(t, d), plannerSchema(t, fresh); got != want {
		t.Errorf("schema differs from a fresh store's:\ngot  %s\nwant %s", got, want)
	}
	if plan, err := PlanMigrations(ctx, d); err != nil || !plan.Noop() || forkTrackPending(ctx, d, forkmigrations.Files) {
		t.Errorf("plan after transition = %+v (%v), want a no-op", plan, err)
	}
	if err := runMigrations(ctx, d); err != nil {
		t.Fatal(err)
	}
	if after := ledgertest.Meta(t, d); len(after) != len(meta) {
		t.Errorf("second run changed schema_meta")
	}
}

// TestPlannerTrackLaterUpstream: a later upstream release with its own 262-271
// reaches the deployed store through this build directly, after a plain
// upstream binary skipped the recorded 262-270, or after the store was
// transitioned and a plain upstream binary migrated it; each upstream step
// runs exactly once and the fork track stays recorded.
func TestPlannerTrackLaterUpstream(t *testing.T) {
	ctx := context.Background()
	plain := func(t *testing.T, d *sql.DB) {
		t.Helper()
		_, had := ledgertest.Meta(t, d)[forktrack.TransitionKey]
		if !had {
			if _, err := d.ExecContext(ctx, `INSERT INTO schema_meta(key, value) VALUES (?, 'staging')`, forktrack.TransitionKey); err != nil {
				t.Fatal(err)
			}
		}
		if err := runMigrationsTracks(ctx, d, defaultMigrationLockWait, plannerUpstreamLineage(t, true), lateSteps, nil); err != nil {
			t.Fatalf("plain upstream binary: %v", err)
		}
		if !had {
			if _, err := d.ExecContext(ctx, `DELETE FROM schema_meta WHERE key = ?`, forktrack.TransitionKey); err != nil {
				t.Fatal(err)
			}
		}
	}
	// forkTrackBuild is a planner build from when its track landed
	// (upstream through 261 plus the planner's own track numbering); this
	// build's real upstream 262 would take the number the synthetic later
	// release uses.
	forkTrackBuild := func(d *sql.DB) error {
		return runMigrationsTracks(ctx, d, defaultMigrationLockWait, plannerUpstreamLineage(t, false), lateSteps, plannerTrackFS(t, len(plannerOrderFiles)))
	}
	for _, tc := range []struct {
		name  string
		stage func(t *testing.T) *sql.DB
	}{
		{"this build first", stagePlannerPreTrackStore},
		{"plain upstream binary first", func(t *testing.T) *sql.DB {
			d := stagePlannerPreTrackStore(t)
			plain(t, d)
			if plannerTableExists(t, d, "upstream_later_262") || !plannerTableExists(t, d, "upstream_later_271") {
				t.Fatal("staging: the plain binary should skip the recorded 262-270 and run 271")
			}
			return d
		}},
		{"on the fork track, then a plain upstream binary", func(t *testing.T) *sql.DB {
			d := stagePlannerPreTrackStore(t)
			if err := forkTrackBuild(d); err != nil {
				t.Fatal(err)
			}
			plain(t, d)
			return d
		}},
		{"fresh, then a plain upstream binary", func(t *testing.T) *sql.DB {
			d := ledgertest.OpenRaw(t)
			if err := forkTrackBuild(d); err != nil {
				t.Fatal(err)
			}
			if _, ok := ledgertest.Meta(t, d)[forktrack.TransitionKey]; ok {
				t.Fatal("a fresh store has a transition marker")
			}
			plain(t, d)
			return d
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := tc.stage(t)
			if err := runMigrationsTracks(ctx, d, defaultMigrationLockWait, plannerUpstreamLineage(t, true), lateSteps, forkmigrations.Files); err != nil {
				t.Fatalf("this build: %v", err)
			}
			meta := ledgertest.Meta(t, d)
			for v := 262; v <= 271; v++ {
				if !plannerTableExists(t, d, fmt.Sprintf("upstream_later_%d", v)) || meta[migplan.StepKey(v)] != migplan.RecordApplied {
					t.Errorf("upstream's %d did not run (record %q)", v, meta[migplan.StepKey(v)])
				}
			}
			if meta[migplan.VersionKey] != "271" {
				t.Errorf("version %q, want 271", meta[migplan.VersionKey])
			}
			assertPlannerForkTrackApplied(t, d)
			assertConverged(t, d)
			if err := runMigrationsTracks(ctx, d, defaultMigrationLockWait, plannerUpstreamLineage(t, true), lateSteps, forkmigrations.Files); err != nil {
				t.Fatalf("second run: %v", err)
			}
		})
	}
}

// TestPlannerTrackOnUpstreamStore: a store only upstream binaries migrated
// (with or without upstream's own 262-271) gets the fork track run, its own
// records untouched and no transition marker.
func TestPlannerTrackOnUpstreamStore(t *testing.T) {
	ctx := context.Background()
	for _, later := range []bool{false, true} {
		d := ledgertest.OpenRaw(t)
		lineage := plannerUpstreamLineage(t, later)
		if err := runMigrationsTracks(ctx, d, defaultMigrationLockWait, lineage, lateSteps, nil); err != nil {
			t.Fatal(err)
		}
		before := ledgertest.Meta(t, d)
		if err := runMigrationsTracks(ctx, d, defaultMigrationLockWait, lineage, lateSteps, forkmigrations.Files); err != nil {
			t.Fatal(err)
		}
		after := ledgertest.Meta(t, d)
		for k, v := range before {
			if after[k] != v {
				t.Errorf("later=%v: upstream record %s changed %q -> %q", later, k, v, after[k])
			}
		}
		if _, ok := after[forktrack.TransitionKey]; ok {
			t.Errorf("later=%v: transition marker on an upstream store", later)
		}
		assertPlannerForkTrackApplied(t, d)
		if !plannerTableExists(t, d, "briefing_snapshots") {
			t.Errorf("later=%v: fork track did not run", later)
		}
	}
}
