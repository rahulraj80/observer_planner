package db

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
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

// forkTrackFileNames lists the fork track's files, ascending.
func forkTrackFileNames(t *testing.T) []string {
	t.Helper()
	steps, err := forktrack.Steps(forkmigrations.Files)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(steps))
	for _, s := range steps {
		out = append(out, s.File)
	}
	return out
}

func assertPlannerForkTrackApplied(t *testing.T, d *sql.DB) {
	t.Helper()
	meta := ledgertest.Meta(t, d)
	for n := 1; n <= len(forkTrackFileNames(t)); n++ {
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
		if e.version > forkTrackTransition.Base {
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
	for i, name := range forkTrackFileNames(t) {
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

// TestForkTrackTransitionOnDeployedStore: the 262-270 records move to
// fork-track F001-F009 without any fork step running again, upstream's own
// steps from 262 on (this build's lineage) then run once, every object the
// store had is unchanged, the schema equals a fresh store's, and the store
// settles.
func TestForkTrackTransitionOnDeployedStore(t *testing.T) {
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
		if e.version > forkTrackTransition.Base {
			upstreamOwn[e.version] = true
		}
	}
	var ran []string
	forkStepRan = func(file string) { ran = append(ran, file) }
	t.Cleanup(func() { forkStepRan = nil })
	if err := runMigrations(ctx, d); err != nil {
		t.Fatalf("runMigrations: %v", err)
	}
	if len(ran) != 0 {
		t.Errorf("fork steps ran again on a store that had them: %v", ran)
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
	if !plannerTableExists(t, d, upstreamStep262Table) {
		t.Errorf("upstream's 262 did not run after the transition")
	}
	assertPlannerForkTrackApplied(t, d)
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

// TestForkTrackLaterUpstream: a later upstream release with its own 262-271
// reaches the deployed store through this build directly, after a plain
// upstream binary skipped the recorded 262-270, or after the store was
// transitioned and a plain upstream binary migrated it; each upstream step
// runs exactly once and the fork track stays recorded.
func TestForkTrackLaterUpstream(t *testing.T) {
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
	// forkTrackBuild is a fork build from when the track landed (upstream
	// through 261 plus the fork track); this build's real upstream 262 would
	// take the number the synthetic later release uses.
	forkTrackBuild := func(d *sql.DB) error {
		return runMigrationsTracks(ctx, d, defaultMigrationLockWait, plannerUpstreamLineage(t, false), lateSteps, forkmigrations.Files)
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
			if err := runMigrationsTracks(ctx, d, defaultMigrationLockWait, plannerUpstreamLineage(t, true), lateSteps, forkmigrations.Files); err != nil {
				t.Fatalf("second run: %v", err)
			}
		})
	}
}

// TestForkTrackOnUpstreamStore: a store only upstream binaries migrated
// (with or without upstream's own 262-271) gets the fork track run, its own
// records untouched and no transition marker.
func TestForkTrackOnUpstreamStore(t *testing.T) {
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

// TestForkTrackFilesAreClosed pins the planner's node fork track and its
// transition.
func TestForkTrackFilesAreClosed(t *testing.T) {
	want := "F001_briefing_snapshots.sql,F002_analysis_calls.sql,F003_turn_kind.sql,F004_license_usage.sql,F005_dispatch_benefit.sql,F006_cross_provider.sql,F007_session_summaries_fts.sql,F008_telemetry_staging.sql,F009_telemetry_staged_dedup.sql"
	if got := strings.Join(forkTrackFileNames(t), ","); got != want {
		t.Errorf("fork track = %s\nwant %s", got, want)
	}
	if forkTrackTransition.Base != 261 || len(forkTrackTransition.Moves) != 9 {
		t.Errorf("forkTrackTransition changed: %+v", forkTrackTransition)
	}
	for i, mv := range forkTrackTransition.Moves {
		if mv.From != 262+i || mv.To != i+1 {
			t.Errorf("move %d = %+v", i, mv)
		}
	}
}
