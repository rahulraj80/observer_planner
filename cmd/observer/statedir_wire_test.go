package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/statedir"
)

// TestCommandsReportALostStateDirInWords: on 2026-12-08 `observer status`
// and `observer doctor` both died with "ensure db dir: mkdir
// /home/ubuntu/.observer: file exists" because the state directory was a
// symlink to a deleted target. Every command that opens the database goes
// through loadConfigAndDB or a sibling that calls ensureDBDir, so the
// message is checked here once.
func TestCommandsReportALostStateDirInWords(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need a privilege on Windows")
	}
	base := t.TempDir()
	target := filepath.Join(base, "home_tmp", ".observer")
	link := filepath.Join(base, ".observer")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(base, "config.toml")
	cfg := "[observer]\ndb_path = \"" + filepath.Join(link, "observer.db") + "\"\n"
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	_, database, closeDB, err := loadConfigAndDB(context.Background(), cfgPath)
	if closeDB != nil {
		defer closeDB()
	}
	if err == nil {
		_ = database
		t.Fatal("a dangling state directory must not open a database")
	}
	e, ok := statedir.AsError(err)
	if !ok || e.Report.Verdict != statedir.DanglingSymlink {
		t.Fatalf("want a dangling-symlink state directory error, got %v", err)
	}
	msg := err.Error()
	for _, want := range []string{link, target, "does not exist"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q: %s", want, msg)
		}
	}
	for _, bad := range []string{"file exists", "ensure db dir"} {
		if strings.Contains(msg, bad) {
			t.Errorf("message still carries %q: %s", bad, msg)
		}
	}
	if _, lerr := os.Lstat(target); lerr == nil {
		t.Fatal("the command must not create the deleted target")
	}
}
