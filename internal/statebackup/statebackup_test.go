package statebackup

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClassifyTable(t *testing.T) {
	const reg = fs.FileMode(0o600)
	cases := []struct {
		rel  string
		size int64
		mode fs.FileMode
		want Decision
	}{
		{"config.toml", 2000, reg, Copy},
		{"guard-posture.key", 65, reg, Copy},
		{"guard-org-lock.json", 179, reg, Copy},
		{"loc-editor-token", 65, reg, Copy},
		{"route-hold.json", 300, reg, Copy},
		{"security/posture.json", 500, reg, Copy},
		{"a-file-a-later-feature-adds", 10, reg, Copy},
		{"observer.db", 3 << 30, reg, SkipDatabase},
		{"observer.db-wal", 1 << 20, reg, SkipDatabase},
		{"observer.db-shm", 32768, reg, SkipDatabase},
		{"archive.db", 1 << 20, reg, SkipDatabase},
		{"observer-3257129.lock", 223, reg, SkipRuntime},
		{"retention.lock", 0, reg, SkipRuntime},
		{"daemon.log", 1 << 20, reg, SkipRuntime},
		{"activity.stamp", 0, reg, SkipRuntime},
		{"hook-lifecycle.jsonl", 236, reg, SkipRuntime},
		{"hook-lifecycle.jsonl.aside-1797234010365348081", 233, reg, SkipRuntime},
		{"dashboard-listen.json", 39, reg, SkipRuntime},
		{"attach/attach.lock", 0, reg, SkipRuntime},
		{"security/attach/attach.sock", 0, reg, SkipRuntime},
		{"tmp/anything", 10, reg, SkipRuntime},
		{"workspaces/repo/main.go", 10, reg, SkipRuntime},
		{"footprint.json", 10, reg, SkipRuntime},
		{"footprint-diagnosis/20261214T000000Z/cpu.pprof", 10, reg, SkipRuntime},
		{".node-intervention-1596773491.tmp", 411, reg, SkipRuntime},
		{"config.toml.bak-20261128-orgenrol", 15775, reg, SkipRuntime},
		{"big.bin", DefaultMaxFileBytes + 1, reg, SkipLarge},
		{"sub", 0, fs.ModeDir | 0o700, SkipNotRegular},
		{"link", 0, fs.ModeSymlink, SkipNotRegular},
	}
	for _, c := range cases {
		if got := Classify(c.rel, c.size, c.mode, DefaultMaxFileBytes); got != c.want {
			t.Errorf("Classify(%q) = %q, want %q", c.rel, got, c.want)
		}
	}
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The incident, end to end: the state directory is deleted, and the copies
// put the settings and the keys back.
func TestBackupThenLoseTheDirectoryThenRestore(t *testing.T) {
	base := t.TempDir()
	state, backup := filepath.Join(base, "state"), filepath.Join(base, "backup")
	write(t, filepath.Join(state, "config.toml"), "[observer]\n")
	write(t, filepath.Join(state, "guard-posture.key"), "key-1")
	write(t, filepath.Join(state, "security", "posture.json"), "{}")
	write(t, filepath.Join(state, "observer.db"), "database")
	write(t, filepath.Join(state, "observer-1.lock"), "pid")
	write(t, filepath.Join(state, "attach", "attach.lock"), "")

	clock := time.Unix(1000, 0)
	opts := Options{Now: func() time.Time { return clock }}
	res, err := Run(state, backup, opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Copied != 3 || res.Skipped[SkipDatabase] != 1 || res.Skipped[SkipRuntime] != 1 {
		t.Fatalf("first pass = %+v", res)
	}

	// An idle machine writes nothing: not a file, not the manifest.
	before, _ := os.Stat(filepath.Join(backup, manifestName))
	clock = clock.Add(time.Hour)
	res, err = Run(state, backup, opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Copied != 0 || res.Unchanged != 3 || res.BytesWritten != 0 {
		t.Fatalf("idle pass = %+v", res)
	}
	after, _ := os.Stat(filepath.Join(backup, manifestName))
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("an idle pass rewrote the manifest")
	}

	// A changed file is copied and the old copy is kept as a version.
	write(t, filepath.Join(state, "guard-posture.key"), "key-2")
	res, err = Run(state, backup, opts)
	if err != nil {
		t.Fatal(err)
	}
	if res.Copied != 1 || res.Unchanged != 2 {
		t.Fatalf("after one change = %+v", res)
	}
	if got := read(t, filepath.Join(backup, filesDir, "guard-posture.key.~1")); got != "key-1" {
		t.Fatalf("previous version = %q", got)
	}

	// Another program deletes the whole state directory.
	if err := os.RemoveAll(state); err != nil {
		t.Fatal(err)
	}
	// A pass over a missing directory fails and must not disturb the copies.
	if _, err := Run(state, backup, opts); err == nil {
		t.Fatal("a pass over a missing state directory must fail")
	}
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(state, "config.toml"), "written by the person meanwhile")
	restored, err := Restore(backup, state)
	if err != nil {
		t.Fatal(err)
	}
	if len(restored) != 2 {
		t.Fatalf("restored = %+v, want the key and the posture", restored)
	}
	if got := read(t, filepath.Join(state, "guard-posture.key")); got != "key-2" {
		t.Fatalf("restored key = %q", got)
	}
	if got := read(t, filepath.Join(state, "config.toml")); got != "written by the person meanwhile" {
		t.Fatal("Restore overwrote a file that exists")
	}
	if _, err := os.Stat(filepath.Join(state, "observer.db")); err == nil {
		t.Fatal("the database is not this package's to restore")
	}
	if fi, _ := os.Stat(filepath.Join(state, "guard-posture.key")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("restored mode = %v", fi.Mode().Perm())
	}
}

func TestVersionsAreBounded(t *testing.T) {
	base := t.TempDir()
	state, backup := filepath.Join(base, "state"), filepath.Join(base, "backup")
	for i := 0; i < 8; i++ {
		write(t, filepath.Join(state, "f"), string(rune('a'+i)))
		if _, err := Run(state, backup, Options{KeepVersions: 2}); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(t, filepath.Join(backup, filesDir, "f")); got != "h" {
		t.Fatalf("newest = %q", got)
	}
	if got := read(t, filepath.Join(backup, filesDir, "f.~1")); got != "g" {
		t.Fatalf("~1 = %q", got)
	}
	if got := read(t, filepath.Join(backup, filesDir, "f.~2")); got != "f" {
		t.Fatalf("~2 = %q", got)
	}
	if _, err := os.Stat(filepath.Join(backup, filesDir, "f.~3")); err == nil {
		t.Fatal("a third old version was kept with KeepVersions 2")
	}
}

func TestACorruptCopyIsNotRestored(t *testing.T) {
	base := t.TempDir()
	state, backup := filepath.Join(base, "state"), filepath.Join(base, "backup")
	write(t, filepath.Join(state, "k"), "good")
	if _, err := Run(state, backup, Options{}); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(backup, filesDir, "k"), "bad!")
	if err := os.Remove(filepath.Join(state, "k")); err != nil {
		t.Fatal(err)
	}
	restored, err := Restore(backup, state)
	if err != nil || len(restored) != 0 {
		t.Fatalf("restored = %+v, err = %v", restored, err)
	}
}

func TestDefaultDirAndInside(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	cases := []struct {
		goos string
		env  map[string]string
		want string
	}{
		{"linux", nil, filepath.Join("/h", ".local", "state", "superbased-observer", "backup")},
		{"linux", map[string]string{"XDG_STATE_HOME": "/x"}, filepath.Join("/x", "superbased-observer", "backup")},
		{"linux", map[string]string{"XDG_STATE_HOME": "relative"}, filepath.Join("/h", ".local", "state", "superbased-observer", "backup")},
		{"darwin", nil, filepath.Join("/h", "Library", "Application Support", "SuperBased", "observer-backup")},
	}
	for _, c := range cases {
		if got := DefaultDir(c.goos, "/h", env(c.env)); got != c.want {
			t.Errorf("DefaultDir(%s) = %q, want %q", c.goos, got, c.want)
		}
	}
	if !Inside("/h/.observer/backup", "/h/.observer") || !Inside("/h/.observer", "/h/.observer") {
		t.Error("a directory under the state directory is inside it")
	}
	if Inside("/h/.local/state/x", "/h/.observer") || Inside("/h/.observer-backup", "/h/.observer") {
		t.Error("a sibling is not inside")
	}
}

// The set of copies is bounded, and the files at the top of the state
// directory are inside the bound whatever a subdirectory holds.
func TestTheSetIsBoundedAndTopLevelFilesComeFirst(t *testing.T) {
	base := t.TempDir()
	state, backup := filepath.Join(base, "state"), filepath.Join(base, "backup")
	for i := 0; i < 10; i++ {
		write(t, filepath.Join(state, "aaa-subdir", string(rune('a'+i))), "0123456789")
	}
	write(t, filepath.Join(state, "zz-config.toml"), "settings")
	res, err := Run(state, backup, Options{MaxFiles: 4})
	if err != nil {
		t.Fatal(err)
	}
	if res.Copied != 4 || res.Skipped[SkipOverBudget] != 7 {
		t.Fatalf("result = %+v", res)
	}
	if _, err := os.Stat(filepath.Join(backup, filesDir, "zz-config.toml")); err != nil {
		t.Fatal("the top-level file was left out of the budget")
	}
	res, err = Run(state, filepath.Join(base, "backup2"), Options{MaxTotalBytes: 25})
	if err != nil {
		t.Fatal(err)
	}
	if res.BytesWritten > 25 || res.Copied != 2 {
		t.Fatalf("size-bounded result = %+v", res)
	}
}

func TestSetName(t *testing.T) {
	a, b := SetName("/home/u/.observer"), SetName("/home/u/.observer-org-demo")
	if a == b || !strings.HasPrefix(a, "observer-") || !strings.HasPrefix(b, "observer-org-demo-") {
		t.Fatalf("names = %q, %q", a, b)
	}
	if SetName("/home/u/.observer/") != a || SetName("/home/u/./.observer") != a {
		t.Fatal("the same directory written differently must get the same name")
	}
	if got := SetName("/"); !strings.HasPrefix(got, "_-") && !strings.HasPrefix(got, "state-") {
		t.Fatalf("root = %q", got)
	}
}
