package main

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/db"
	"github.com/marmutapp/superbased-observer/internal/statebackup"
	"github.com/marmutapp/superbased-observer/internal/storehealth"
)

// protectFixture is a state directory with a small WAL database and two
// critical files, backed up once, and a lifeline on the database.
type protectFixture struct {
	base, state, backupRoot, backup, dbPath string
	lifeline                                *db.Lifeline
}

func newProtectFixture(t *testing.T, stateDir string) *protectFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not let an open database be deleted")
	}
	base := t.TempDir()
	if stateDir == "" {
		stateDir = filepath.Join(base, "state")
	}
	// backupRoot is what [protect] backup_dir names; the copies of this
	// state directory live in its own folder under it.
	f := &protectFixture{base: base, state: stateDir, backupRoot: filepath.Join(base, "backup"), dbPath: filepath.Join(stateDir, "observer.db")}
	f.backup = filepath.Join(f.backupRoot, statebackup.SetName(stateDir))
	if err := os.MkdirAll(resolvePath(stateDir), 0o700); err != nil {
		t.Fatal(err)
	}
	w, err := sql.Open("sqlite", "file:"+f.dbPath+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if _, err := w.Exec("CREATE TABLE t (x INTEGER)"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		if _, err := w.Exec("INSERT INTO t VALUES (?)", i); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{"config.toml": "[observer]\n", "guard-posture.key": "secret-key"} {
		if err := os.WriteFile(filepath.Join(stateDir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := statebackup.Run(stateDir, f.backup, statebackup.Options{}); err != nil {
		t.Fatal(err)
	}
	l, err := db.OpenLifeline(context.Background(), f.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	f.lifeline = l
	return f
}

func (f *protectFixture) rows(t *testing.T, path string) int {
	t.Helper()
	r, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var n int
	if err := r.QueryRow("SELECT count(*) FROM t").Scan(&n); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return n
}

func (f *protectFixture) recover(t *testing.T, cause storehealth.Cause, plan storehealth.RecoveryPlan) recoveryRecord {
	t.Helper()
	return recoverStore(context.Background(), recoverEnv{
		dbPath: f.dbPath, backupDir: f.backup, recordDir: f.backup, lifeline: f.lifeline, plan: plan,
		snap: storehealth.Snapshot{State: storehealth.Unavailable, Cause: cause, Summary: "test", Since: time.Now()},
		now:  time.Now(),
	})
}

var restorePlan = storehealth.RecoveryPlan{Act: true, DB: storehealth.DBRestore, Restart: true}

// The state directory is deleted under the daemon: the directory, the
// database and the critical files all come back.
func TestRecoverStoreAfterTheStateDirectoryIsDeleted(t *testing.T) {
	f := newProtectFixture(t, "")
	if err := os.RemoveAll(f.state); err != nil {
		t.Fatal(err)
	}
	rec := f.recover(t, storehealth.CauseStateDir, restorePlan)
	if rec.Outcome != "restored" || !rec.DatabaseRestored || !rec.StateDirUsable {
		t.Fatalf("record = %+v", rec)
	}
	if got := f.rows(t, f.dbPath); got != 40 {
		t.Fatalf("restored database has %d rows, want 40", got)
	}
	for _, name := range []string{"config.toml", "guard-posture.key"} {
		if _, err := os.Stat(filepath.Join(f.state, name)); err != nil {
			t.Fatalf("%s was not restored: %v", name, err)
		}
	}
	if len(rec.FilesRestored) != 2 {
		t.Fatalf("FilesRestored = %v", rec.FilesRestored)
	}
	if got, ok := readRecoveryRecord(f.state); !ok || got.Outcome != "restored" || len(got.Steps) == 0 {
		t.Fatalf("the record in the state directory = %+v, %v", got, ok)
	}
	inc, _ := filepath.Glob(filepath.Join(f.backup, "incidents", "*.json"))
	if len(inc) != 1 {
		t.Fatalf("incident records in the backup directory = %v", inc)
	}
	// A second loss moments later is not repaired automatically, also
	// when the state directory, and the record in it, is deleted again.
	if recoveryAllowed(f.state, f.backup, time.Now()) {
		t.Fatal("a recovery moments after the last one must not be allowed")
	}
	if err := os.RemoveAll(f.state); err != nil {
		t.Fatal(err)
	}
	if recoveryAllowed(f.state, f.backup, time.Now()) {
		t.Fatal("deleting the directory again must not reset the cooldown")
	}
	if !recoveryAllowed(f.state, f.backup, time.Now().Add(recoveryCooldown+time.Second)) {
		t.Fatal("a recovery after the cooldown must be allowed")
	}
}

// The incident's exact shape: the state directory is a link and its target
// is deleted. The target is created again; the link is not touched.
func TestRecoverStoreAfterTheLinkTargetIsDeleted(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "home_tmp", "observer")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "dot-observer")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symlinks here")
	}
	f := newProtectFixture(t, link)
	if err := os.RemoveAll(filepath.Join(base, "home_tmp")); err != nil {
		t.Fatal(err)
	}
	rec := f.recover(t, storehealth.CauseStateDir, restorePlan)
	if rec.Outcome != "restored" {
		t.Fatalf("record = %+v", rec)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link must still be a link")
	}
	if got := f.rows(t, filepath.Join(target, "observer.db")); got != 40 {
		t.Fatalf("rows = %d", got)
	}
}

// A hook process created an empty database at the path after the loss: it
// is moved aside, never overwritten, and the real one is written back.
func TestRecoverStoreMovesAFreshDatabaseAside(t *testing.T) {
	f := newProtectFixture(t, "")
	if err := os.RemoveAll(f.state); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(f.state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.dbPath, []byte("a fresh file"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := f.recover(t, storehealth.CauseDatabaseReplaced, restorePlan)
	if rec.Outcome != "restored" {
		t.Fatalf("record = %+v", rec)
	}
	aside, _ := filepath.Glob(f.dbPath + ".displaced-*")
	if len(aside) != 1 {
		t.Fatalf("displaced files = %v", aside)
	}
	if b, _ := os.ReadFile(aside[0]); string(b) != "a fresh file" {
		t.Fatal("the displaced file was changed")
	}
	if got := f.rows(t, f.dbPath); got != 40 {
		t.Fatalf("rows = %d", got)
	}
}

// A person put a full database at the path: it is kept, and the one the
// daemon was using is saved beside the backups.
func TestRecoverStoreKeepsADatabaseAPersonRestored(t *testing.T) {
	f := newProtectFixture(t, "")
	if err := os.Remove(f.dbPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.dbPath, []byte("the person's database"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := f.recover(t, storehealth.CauseDatabaseReplaced, storehealth.RecoveryPlan{Act: true, DB: storehealth.DBRescue, Restart: true})
	if rec.Outcome != "rescued" || rec.DatabaseRestored {
		t.Fatalf("record = %+v", rec)
	}
	if b, _ := os.ReadFile(f.dbPath); string(b) != "the person's database" {
		t.Fatal("the database at the path was touched")
	}
	if !strings.HasPrefix(rec.DatabaseRescuedTo, filepath.Join(f.backup, "rescued")) || f.rows(t, rec.DatabaseRescuedTo) != 40 {
		t.Fatalf("rescue copy = %q", rec.DatabaseRescuedTo)
	}
}

// The directory cannot be repaired (a file is in the way): nothing is
// removed, and the database is saved to the backup directory.
func TestRecoverStoreRescuesWhenTheDirectoryCannotBeRepaired(t *testing.T) {
	f := newProtectFixture(t, "")
	if err := os.RemoveAll(f.state); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.state, []byte("in the way"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := f.recover(t, storehealth.CauseStateDir, restorePlan)
	if rec.Outcome != "rescued" || rec.StateDirUsable {
		t.Fatalf("record = %+v", rec)
	}
	if b, _ := os.ReadFile(f.state); string(b) != "in the way" {
		t.Fatal("the file in the way was touched")
	}
	if f.rows(t, rec.DatabaseRescuedTo) != 40 {
		t.Fatal("the rescue copy is not complete")
	}
}

func TestProtectBackupDirRefusesADirectoryInsideTheStateDirectory(t *testing.T) {
	f := newProtectFixture(t, "")
	cfg := config.Default()
	cfg.Observer.DBPath = f.dbPath
	cfg.Protect.BackupDir = filepath.Join(f.state, "backup")
	if _, err := protectBackupDir(cfg); err == nil {
		t.Fatal("a backup directory inside the state directory must be refused")
	}
	cfg.Protect.BackupDir = f.backupRoot
	if got, err := protectBackupDir(cfg); err != nil || got != f.backup {
		t.Fatalf("protectBackupDir = %q, %v", got, err)
	}
}

func TestBackupDatabaseWritesOnlyWhenDueAndChanged(t *testing.T) {
	f := newProtectFixture(t, "")
	ctx := context.Background()
	plenty := func(string) (uint64, error) { return 1 << 40, nil }
	week := 7 * 24 * time.Hour
	now := time.Now().Add(time.Minute)

	did, _, err := backupDatabase(ctx, f.dbPath, f.backup, week, now, plenty)
	if err != nil || !did {
		t.Fatalf("first copy: did=%v err=%v", did, err)
	}
	if got := f.rows(t, databaseBackupPath(f.backup)); got != 40 {
		t.Fatalf("copy has %d rows", got)
	}
	if did, why, _ := backupDatabase(ctx, f.dbPath, f.backup, week, now.Add(time.Hour), plenty); did || why == "" {
		t.Fatalf("a copy an hour later must be skipped: did=%v why=%q", did, why)
	}
	if did, why, _ := backupDatabase(ctx, f.dbPath, f.backup, week, now.Add(8*24*time.Hour), plenty); did || !strings.Contains(why, "did not change") {
		t.Fatalf("an unchanged database must not be copied again: did=%v why=%q", did, why)
	}
	none := func(string) (uint64, error) { return 1 << 20, nil }
	later := now.Add(8 * 24 * time.Hour)
	_ = os.Chtimes(f.dbPath, later, later)
	if did, why, _ := backupDatabase(ctx, f.dbPath, f.backup, week, later.Add(8*24*time.Hour), none); did || !strings.Contains(why, "free") {
		t.Fatalf("a full backup disk must skip the copy: did=%v why=%q", did, why)
	}
	if did, _, err := backupDatabase(ctx, f.dbPath, f.backup, week, later.Add(8*24*time.Hour), plenty); err != nil || !did {
		t.Fatalf("a changed database past the interval must be copied: did=%v err=%v", did, err)
	}
}

// writeConfigFor writes a config file that points Observer at the
// fixture's state and backup directories.
func (f *protectFixture) writeConfig(t *testing.T) string {
	t.Helper()
	p := filepath.Join(f.base, "config.toml")
	body := "[observer]\ndb_path = \"" + f.dbPath + "\"\n\n[protect]\nbackup_dir = \"" + f.backupRoot + "\"\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The daemon was not running when the directory was deleted: the next
// start puts the files and the last full database copy back, and says so.
func TestRestoreLostStateAtStart(t *testing.T) {
	f := newProtectFixture(t, "")
	ctx := context.Background()
	cfgPath := f.writeConfig(t)
	var out strings.Builder

	// Nothing is lost: the start touches nothing.
	if restoreLostStateAtStart(ctx, cfgPath, &out) || out.Len() != 0 {
		t.Fatalf("a healthy start must restore nothing: %q", out.String())
	}

	plenty := func(string) (uint64, error) { return 1 << 40, nil }
	if did, _, err := backupDatabase(ctx, f.dbPath, f.backup, time.Hour, time.Now(), plenty); err != nil || !did {
		t.Fatalf("database copy: %v %v", did, err)
	}
	_ = f.lifeline.Close()
	if err := os.RemoveAll(f.state); err != nil {
		t.Fatal(err)
	}
	if !restoreLostStateAtStart(ctx, cfgPath, &out) {
		t.Fatalf("a start on a deleted state directory must restore it: %q", out.String())
	}
	if got := f.rows(t, f.dbPath); got != 40 {
		t.Fatalf("restored database has %d rows", got)
	}
	if _, err := os.Stat(filepath.Join(f.state, "guard-posture.key")); err != nil {
		t.Fatal("the key was not restored")
	}
	for _, want := range []string{"was missing at start", "Restored the database from Observer's own copy", "observer uninstall --purge"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the report does not say %q:\n%s", want, out.String())
		}
	}
	if rec, ok := readRecoveryRecord(f.state); !ok || rec.Outcome != "restored" {
		t.Fatalf("record = %+v, %v", rec, ok)
	}
}

// A first install has no copies of this state directory, and copies of
// another one are not used.
func TestRestoreLostStateAtStartIgnoresAFirstInstallAndForeignCopies(t *testing.T) {
	f := newProtectFixture(t, "")
	ctx := context.Background()
	other := filepath.Join(f.base, "elsewhere", "observer.db")
	p := filepath.Join(f.base, "other.toml")
	body := "[observer]\ndb_path = \"" + other + "\"\n\n[protect]\nbackup_dir = \"" + f.backupRoot + "\"\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if restoreLostStateAtStart(ctx, p, &out) {
		t.Fatalf("copies of another state directory were used: %q", out.String())
	}
	if _, err := os.Stat(filepath.Dir(other)); err == nil {
		t.Fatal("nothing may be created when nothing is restored")
	}
}

func TestPurgeProtectBackupsRemovesOnlyObserverBackups(t *testing.T) {
	f := newProtectFixture(t, "")
	foreign := filepath.Join(f.base, "documents")
	if err := os.MkdirAll(foreign, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, "thesis.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	purgeProtectBackups(&out, []string{f.backup, foreign}, true)
	if _, err := os.Stat(f.backup); err != nil {
		t.Fatal("a dry run removed the backups")
	}
	purgeProtectBackups(&out, []string{f.backup, foreign}, false)
	if _, err := os.Stat(f.backup); err == nil {
		t.Fatal("the backups were not removed")
	}
	if _, err := os.Stat(filepath.Join(foreign, "thesis.txt")); err != nil {
		t.Fatal("a directory that is not Observer's backup was removed")
	}
}

// A snapper snapshot holds the state directory: `observer db restore`
// finds it, and restores the database and the missing key from it.
func TestDBRestoreFromAFilesystemSnapshot(t *testing.T) {
	f := newProtectFixture(t, "")
	ctx := context.Background()
	_ = f.lifeline.Close()
	cfg := config.Default()
	cfg.Observer.DBPath = f.dbPath
	cfg.Protect.BackupDir = filepath.Join(f.base, "no-backups-here")

	// fsRoot stands for "/": the snapshot of the directory above the state
	// directory, the way snapper lays it out.
	fsRoot := filepath.Join(f.base, "fsroot")
	snapDir := filepath.Join(fsRoot, filepath.Dir(f.state), ".snapshots", "12", "snapshot", filepath.Base(f.state))
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"observer.db", "observer.db-wal", "guard-posture.key"} {
		b, err := os.ReadFile(filepath.Join(f.state, name))
		if err != nil {
			if name == "observer.db-wal" {
				continue
			}
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(snapDir, name), b, 0o400); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(f.state); err != nil {
		t.Fatal(err)
	}

	sources := findDBRestoreSources(cfg, fsRoot)
	if len(sources) != 1 || !strings.Contains(sources[0].What, "snapper snapshot 12") || !sources[0].Stage {
		t.Fatalf("sources = %+v", sources)
	}
	var out strings.Builder
	if err := runDBRestore(ctx, cfg, sources[0], false, &out); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if got := f.rows(t, f.dbPath); got != 40 {
		t.Fatalf("restored database has %d rows", got)
	}
	if _, err := os.Stat(filepath.Join(f.state, "guard-posture.key")); err != nil {
		t.Fatal("the key in the snapshot was not put back")
	}
	if _, err := os.Stat(f.dbPath + ".restore-stage"); err == nil {
		t.Fatal("the staging folder was left behind")
	}

	// A second restore stops at the database in place, unless asked to
	// replace it; then the one in place is renamed, not removed.
	if err := runDBRestore(ctx, cfg, sources[0], false, &out); err == nil || !strings.Contains(err.Error(), "--replace") {
		t.Fatalf("a restore over a database in place must be refused: %v", err)
	}
	if err := runDBRestore(ctx, cfg, dbRestoreSource{Path: snapDir}, true, &out); err != nil {
		t.Fatalf("restore from a directory with --replace: %v", err)
	}
	aside, _ := filepath.Glob(f.dbPath + ".displaced-*")
	if len(aside) == 0 {
		t.Fatal("the database in place was not kept aside")
	}
	if got := f.rows(t, f.dbPath); got != 40 {
		t.Fatalf("after replace: %d rows", got)
	}
}

func TestDBRestoreRefusesAFileThatIsNotADatabase(t *testing.T) {
	f := newProtectFixture(t, "")
	_ = f.lifeline.Close()
	junk := filepath.Join(f.base, "junk.db")
	if err := os.WriteFile(junk, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.dbPath); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Observer.DBPath = f.dbPath
	var out strings.Builder
	if err := runDBRestore(context.Background(), cfg, dbRestoreSource{Path: junk, Stage: true}, false, &out); err == nil {
		t.Fatal("a file that is not a database must be refused")
	}
	if _, err := os.Stat(f.dbPath); err == nil {
		t.Fatal("nothing may be written at the database path when the source is refused")
	}
}

// After a reset the person asked for, a start does not bring back what
// they removed, though a copy of it still exists.
func TestRestoreLostStateAtStartRespectsADeliberateReset(t *testing.T) {
	f := newProtectFixture(t, "")
	t.Setenv("XDG_STATE_HOME", filepath.Join(f.base, "xdg-state"))
	t.Setenv("HOME", f.base)
	ctx := context.Background()
	cfgPath := f.writeConfig(t)
	plenty := func(string) (uint64, error) { return 1 << 40, nil }
	if did, _, err := backupDatabase(ctx, f.dbPath, f.backup, time.Hour, time.Now().Add(-time.Hour), plenty); err != nil || !did {
		t.Fatalf("database copy: %v %v", did, err)
	}
	_ = f.lifeline.Close()
	if err := os.RemoveAll(f.state); err != nil {
		t.Fatal(err)
	}
	if !deliberateResetAt(f.state).IsZero() {
		t.Fatal("no reset was recorded yet")
	}
	noteDeliberateReset(f.state, time.Now())
	var out strings.Builder
	restoreLostStateAtStart(ctx, cfgPath, &out)
	if _, err := os.Stat(f.dbPath); err == nil {
		t.Fatalf("a database older than the reset was brought back:\n%s", out.String())
	}
}
