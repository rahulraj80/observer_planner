package db

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func openWALWriter(t *testing.T, path string) *sql.DB {
	t.Helper()
	w, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	if _, err := w.Exec("CREATE TABLE IF NOT EXISTS t (x INTEGER)"); err != nil {
		t.Fatal(err)
	}
	return w
}

func countRows(t *testing.T, path string) int {
	t.Helper()
	r, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var n int
	if err := r.QueryRow("SELECT count(*) FROM t").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestLifelineSurvivesADeletedStateDirectory is the 2026-12-08 incident in
// one test: the directory holding the database is deleted while the daemon
// runs, and the lifeline still yields a full, consistent copy, including
// rows committed after the lifeline was opened.
func TestLifelineSurvivesADeletedStateDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not let an open file be deleted, so there is nothing to recover from")
	}
	ctx := context.Background()
	base := t.TempDir()
	state := filepath.Join(base, "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(state, "observer.db")
	w := openWALWriter(t, dbPath)
	for i := 0; i < 10; i++ {
		if _, err := w.Exec("INSERT INTO t VALUES (?)", i); err != nil {
			t.Fatal(err)
		}
	}

	l, err := OpenLifeline(ctx, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if n, err := l.Tables(ctx); err != nil || n != 1 {
		t.Fatalf("Tables = %d, %v", n, err)
	}
	// Rows written after the lifeline opened, some still only in the WAL.
	for i := 10; i < 25; i++ {
		if _, err := w.Exec("INSERT INTO t VALUES (?)", i); err != nil {
			t.Fatal(err)
		}
	}

	// Another program deletes the whole state directory.
	if err := os.RemoveAll(state); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dbPath); err == nil {
		t.Fatal("the database file should be gone")
	}

	rescue := filepath.Join(base, "rescue")
	if err := os.Mkdir(rescue, 0o700); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(rescue, "observer.db")
	if err := l.SnapshotInto(ctx, dest); err != nil {
		t.Fatalf("SnapshotInto after the directory was deleted: %v", err)
	}
	if got := countRows(t, dest); got != 25 {
		t.Fatalf("the rescued copy has %d rows, want 25", got)
	}
	if fi, err := os.Stat(dest); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("the rescued copy must be owner-only: %v %v", fi.Mode().Perm(), err)
	}
	if err := l.SnapshotInto(ctx, dest); err == nil {
		t.Fatal("SnapshotInto must not overwrite an existing file")
	}
}

func TestOpenLifelineNeverCreatesADatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	if _, err := OpenLifeline(context.Background(), path); err == nil {
		t.Fatal("a lifeline on a missing file must fail")
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("OpenLifeline created a database")
	}
}
