package statebackup

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFindInSnapshots(t *testing.T) {
	root := t.TempDir()
	const db = "/home/dev/.observer/observer.db"
	put := func(rel string, age time.Duration) string {
		p := filepath.Join(root, rel)
		write(t, p, "db")
		when := time.Now().Add(-age)
		if err := os.Chtimes(p, when, when); err != nil {
			t.Fatal(err)
		}
		return p
	}
	snapperHome := put("/home/.snapshots/41/snapshot/dev/.observer/observer.db", 3*time.Hour)
	snapperRoot := put("/.snapshots/7/snapshot/home/dev/.observer/observer.db", 30*time.Hour)
	zfs := put("/home/dev/.zfs/snapshot/daily-1/.observer/observer.db", 2*time.Hour)
	tsRsync := put("/timeshift/snapshots/2026-12-13_10-00-01/localhost/home/dev/.observer/observer.db", 20*time.Hour)
	tsBtrfs := put("/run/timeshift/backup/timeshift-btrfs/snapshots/2026-12-14_01-00-01/@home/dev/.observer/observer.db", time.Hour)
	// Not copies of this file.
	put("/home/.snapshots/41/snapshot/dev/.observer/other.db", time.Hour)
	if err := os.MkdirAll(filepath.Join(root, "/home/.snapshots/42/snapshot/dev/.observer/observer.db"), 0o700); err != nil {
		t.Fatal(err)
	}

	got := FindInSnapshots(db, root)
	want := []struct {
		path, snapshot string
		kind           SnapshotKind
	}{
		{tsBtrfs, "2026-12-14_01-00-01", Timeshift},
		{zfs, "daily-1", ZFS},
		{snapperHome, "41", Snapper},
		{tsRsync, "2026-12-13_10-00-01", Timeshift},
		{snapperRoot, "7", Snapper},
	}
	if len(got) != len(want) {
		t.Fatalf("found %d copies, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Path != w.path || got[i].Snapshot != w.snapshot || got[i].Kind != w.kind {
			t.Errorf("copy %d = %+v, want %+v", i, got[i], w)
		}
	}
	if len(FindInSnapshots("relative/observer.db", root)) != 0 {
		t.Error("a relative path has no snapshots")
	}
	if len(FindInSnapshots("/nowhere/observer.db", root)) != 0 {
		t.Error("a file no snapshot holds has no copies")
	}
}

func TestRestoreFromDirPutsBackOnlyWhatIsMissing(t *testing.T) {
	base := t.TempDir()
	snap, state := filepath.Join(base, "snapshot"), filepath.Join(base, "state")
	write(t, filepath.Join(snap, "config.toml"), "from the snapshot")
	write(t, filepath.Join(snap, "guard-posture.key"), "key")
	write(t, filepath.Join(snap, "security", "posture.json"), "{}")
	write(t, filepath.Join(snap, "observer.db"), "database")
	write(t, filepath.Join(snap, "observer-1.lock"), "pid")
	write(t, filepath.Join(state, "config.toml"), "the person's own")
	got, err := RestoreFromDir(snap, state, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("restored = %v", got)
	}
	if read(t, filepath.Join(state, "config.toml")) != "the person's own" {
		t.Fatal("an existing file was overwritten")
	}
	if read(t, filepath.Join(state, "security", "posture.json")) != "{}" {
		t.Fatal("a nested file was not restored")
	}
	for _, never := range []string{"observer.db", "observer-1.lock"} {
		if _, err := os.Stat(filepath.Join(state, never)); err == nil {
			t.Fatalf("%s must not be restored by this function", never)
		}
	}
}
