package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/storehealth"
)

// TestGatherStoreFacts walks the faults a probe must tell apart. The verdict
// column is internal/storehealth's rule table applied to what the probe saw.
func TestGatherStoreFacts(t *testing.T) {
	judge := func(f storehealth.Facts) storehealth.Verdict { return storehealth.Judge(f, 0, 0) }
	newDB := func(t *testing.T) (dir, db string) {
		t.Helper()
		dir = filepath.Join(t.TempDir(), "state")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		db = filepath.Join(dir, "observer.db")
		if err := os.WriteFile(db, []byte("db"), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir, db
	}

	t.Run("in place", func(t *testing.T) {
		_, db := newDB(t)
		id := captureStoreIdentity(db)
		if v := judge(gatherStoreFacts(id)); v.State != storehealth.Healthy {
			t.Fatalf("verdict = %+v", v)
		}
	})
	t.Run("database file deleted", func(t *testing.T) {
		_, db := newDB(t)
		id := captureStoreIdentity(db)
		if err := os.Remove(db); err != nil {
			t.Fatal(err)
		}
		if v := judge(gatherStoreFacts(id)); v != (storehealth.Verdict{State: storehealth.Unavailable, Cause: storehealth.CauseDatabaseMissing}) {
			t.Fatalf("verdict = %+v", v)
		}
	})
	t.Run("database file replaced by another", func(t *testing.T) {
		_, db := newDB(t)
		id := captureStoreIdentity(db)
		if err := os.Rename(db, db+".old"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(db, []byte("new"), 0o600); err != nil {
			t.Fatal(err)
		}
		if v := judge(gatherStoreFacts(id)); v != (storehealth.Verdict{State: storehealth.Unavailable, Cause: storehealth.CauseDatabaseReplaced}) {
			t.Fatalf("verdict = %+v", v)
		}
	})
	t.Run("state directory deleted", func(t *testing.T) {
		dir, db := newDB(t)
		id := captureStoreIdentity(db)
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if v := judge(gatherStoreFacts(id)); v != (storehealth.Verdict{State: storehealth.Unavailable, Cause: storehealth.CauseStateDir}) {
			t.Fatalf("verdict = %+v", v)
		}
	})
	// The 2026-12-08 incident.
	t.Run("state directory is a symlink whose target was deleted", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks need a privilege on Windows")
		}
		base := t.TempDir()
		real := filepath.Join(base, "home_tmp", ".observer")
		if err := os.MkdirAll(real, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(base, ".observer")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		db := filepath.Join(link, "observer.db")
		if err := os.WriteFile(db, []byte("db"), 0o600); err != nil {
			t.Fatal(err)
		}
		id := captureStoreIdentity(db)
		if err := os.RemoveAll(filepath.Join(base, "home_tmp")); err != nil {
			t.Fatal(err)
		}
		f := gatherStoreFacts(id)
		if v := judge(f); v != (storehealth.Verdict{State: storehealth.Unavailable, Cause: storehealth.CauseStateDir}) {
			t.Fatalf("verdict = %+v", v)
		}
		if f.Dir.LinkTarget != real {
			t.Fatalf("the probe must name the deleted target, got %q", f.Dir.LinkTarget)
		}
	})
}
