package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/db"
	"github.com/marmutapp/superbased-observer/internal/statebackup"
	"github.com/marmutapp/superbased-observer/internal/statedir"
	"github.com/marmutapp/superbased-observer/internal/storehealth"
)

// protect_start.go: what `observer start` does when it finds its state
// gone before it opens anything (the daemon was not running when the
// directory was deleted, or it was restarted afterwards), and what
// `observer uninstall --purge` does with the copies.
//
// A database that is missing where copies of this very state directory
// exist is a loss, not a first install: the copies are put back, and the
// start says so. A first install has no copies, and a deliberate reset
// (`observer uninstall --purge`) removes them.

// backupPointerName is the file in the default backup location that names
// the directory the user chose instead. The setting itself lives in
// config.toml, which is one of the files a loss takes.
const backupPointerName = "backups-are-in.txt"

// defaultBackupSetDir is where the copies of stateDir go when no directory
// is configured.
func defaultBackupSetDir(stateDir string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(statebackup.DefaultDir(runtime.GOOS, home, os.Getenv), statebackup.SetName(stateDir)), nil
}

// noteBackupLocation keeps the pointer in the default location in step
// with where the copies of stateDir really go. It writes only on a change.
func noteBackupLocation(stateDir, dir string) {
	def, err := defaultBackupSetDir(stateDir)
	if err != nil {
		return
	}
	pointer := filepath.Join(def, backupPointerName)
	if filepath.Clean(dir) == filepath.Clean(def) {
		_ = os.Remove(pointer)
		return
	}
	if b, rerr := os.ReadFile(pointer); rerr == nil && strings.TrimSpace(string(b)) == dir {
		return
	}
	if os.MkdirAll(def, 0o700) == nil {
		_ = os.WriteFile(pointer, []byte(dir+"\n"), 0o600)
	}
}

// findBackupDirs returns the directories that may hold the copies of this
// config's state directory: the configured one, the default, and the one
// the default's pointer names. Missing directories are left out.
func findBackupDirs(cfg config.Config) []string {
	var out []string
	add := func(d string) {
		if d == "" {
			return
		}
		for _, have := range out {
			if have == d {
				return
			}
		}
		if fi, err := os.Stat(d); err == nil && fi.IsDir() { //nolint:gosec // a backup folder path built from this user's own settings
			out = append(out, d)
		}
	}
	stateDir := filepath.Dir(cfg.Observer.DBPath)
	if d, err := protectBackupDir(cfg); err == nil {
		add(d)
	}
	if def, err := defaultBackupSetDir(stateDir); err == nil {
		add(def)
		if b, rerr := os.ReadFile(filepath.Join(def, backupPointerName)); rerr == nil {
			add(strings.TrimSpace(string(b)))
		}
	}
	return out
}

// resetMarkerPath is the file that records a reset the person asked for
// (`observer uninstall --purge`) of the state directory stateDir. It lives
// outside the state directory and outside its backup folder, both of which
// the reset removes.
func resetMarkerPath(stateDir string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(statebackup.DefaultDir(runtime.GOOS, home, os.Getenv), statebackup.SetName(stateDir)+".reset"), nil
}

// noteDeliberateReset records that stateDir was reset on purpose now, so a
// later start does not bring back, from a filesystem snapshot, what the
// person chose to remove.
func noteDeliberateReset(stateDir string, now time.Time) {
	p, err := resetMarkerPath(stateDir)
	if err != nil || os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return
	}
	_ = os.WriteFile(p, []byte(now.UTC().Format(time.RFC3339)+"\n"), 0o600)
}

// deliberateResetAt returns when stateDir was last reset on purpose; the
// zero time when it never was.
func deliberateResetAt(stateDir string) time.Time {
	p, err := resetMarkerPath(stateDir)
	if err != nil {
		return time.Time{}
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339, strings.TrimSpace(string(b)))
	return t
}

// backupIsOf reports whether the copies in backupDir were taken from
// stateDir.
func backupIsOf(backupDir, stateDir string) bool {
	m, err := statebackup.ReadManifest(backupDir)
	if err != nil || m.StateDir == "" {
		return false
	}
	return filepath.Clean(m.StateDir) == filepath.Clean(stateDir) || resolvePath(m.StateDir) == resolvePath(stateDir)
}

// databaseCopies lists the full database copies in backupDir, newest
// first: the scheduled copy and any copy a recovery saved.
func databaseCopies(backupDir string) []string {
	var found []string
	if p := databaseBackupPath(backupDir); regularFileAt(p) {
		found = append(found, p)
	}
	rescued, _ := filepath.Glob(filepath.Join(backupDir, "rescued", "*.db"))
	found = append(found, rescued...)
	sort.SliceStable(found, func(i, j int) bool {
		a, aerr := os.Stat(found[i])
		b, berr := os.Stat(found[j])
		return aerr == nil && berr == nil && a.ModTime().After(b.ModTime())
	})
	return found
}

func regularFileAt(p string) bool {
	fi, err := os.Stat(p) //nolint:gosec // a path under Observer's own state or backup directory
	return err == nil && fi.Mode().IsRegular()
}

// startRestoreSources finds what a start may restore stateDir from:
// Observer's own backup folder of it and the filesystem snapshots that
// hold its database. A copy older than a reset the person asked for is
// what they removed on purpose; it is not offered here (`observer db
// restore` still lists it).
func startRestoreSources(cfg config.Config, stateDir string) (backupDir string, snapshots []statebackup.SnapshotCopy, resetAt time.Time) {
	for _, d := range findBackupDirs(cfg) {
		if backupIsOf(d, stateDir) {
			backupDir = d
			break
		}
	}
	resetAt = deliberateResetAt(stateDir)
	if backupDir != "" && !resetAt.IsZero() {
		if m, merr := statebackup.ReadManifest(backupDir); merr == nil && !m.UpdatedAt.After(resetAt) {
			backupDir = "" // every copy in it is from before the reset
		}
	}
	for _, sc := range statebackup.FindInSnapshots(cfg.Observer.DBPath, "") {
		if sc.ModTime.After(resetAt) {
			snapshots = append(snapshots, sc)
		}
	}
	return backupDir, snapshots, resetAt
}

// restoreDatabaseFromLadder restores the database at dbPath from the first
// source that works: Observer's own copies first (they are exact), then
// filesystem snapshots, newest first within each. It writes what it did
// into rec.
func restoreDatabaseFromLadder(ctx context.Context, rec *recoveryRecord, dbPath, backupDir string, snapshots []statebackup.SnapshotCopy, resetAt time.Time) {
	stateDir := filepath.Dir(dbPath)
	step := func(format string, a ...any) { rec.Steps = append(rec.Steps, fmt.Sprintf(format, a...)) }
	type source struct {
		path, what string
		snapshot   bool
	}
	var ladder []source
	if backupDir != "" {
		for _, p := range databaseCopies(backupDir) {
			if fi, ferr := os.Stat(p); ferr == nil && fi.ModTime().After(resetAt) {
				ladder = append(ladder, source{path: p, what: "Observer's own copy"})
			}
		}
	}
	for _, sc := range snapshots {
		ladder = append(ladder, source{path: sc.Path, what: fmt.Sprintf("the %s snapshot %s", sc.Kind, sc.Snapshot), snapshot: true})
	}
	for _, src := range ladder {
		if rerr := restoreDatabaseFromFile(ctx, src.path, dbPath, src.snapshot); rerr != nil {
			step("Could not restore the database from %s (%s): %v.", src.what, src.path, rerr)
			continue
		}
		age := "unknown age"
		if fi, ferr := os.Stat(src.path); ferr == nil {
			age = "written " + fi.ModTime().UTC().Format("2006-01-02 15:04 UTC")
		}
		step("Restored the database from %s, %s (%s). What was captured after it is not in the database.", src.what, src.path, age)
		if src.snapshot {
			if files, ferr := statebackup.RestoreFromDir(filepath.Dir(src.path), stateDir, statebackup.Options{}); ferr == nil && len(files) > 0 {
				rec.FilesRestored = append(rec.FilesRestored, files...)
				step("Put back %d files from the same snapshot.", len(files))
			}
		}
		rec.DatabaseRestored = true
		rec.Outcome = "restored"
		return
	}
}

// restoreLostStateAtStart puts Observer's state back when `observer start`
// finds the database missing and copies of this state directory exist. It
// reports what it did on out and returns whether anything was restored. It
// never overwrites a file and never removes one.
func restoreLostStateAtStart(ctx context.Context, configPath string, out io.Writer) bool {
	cfg, err := config.Load(config.LoadOptions{GlobalPath: configPath})
	if err != nil || !cfg.Protect.Backup || !cfg.Protect.Recover {
		return false
	}
	dbPath := cfg.Observer.DBPath
	if regularFileAt(dbPath) {
		return false
	}
	stateDir := filepath.Dir(dbPath)
	rep := statedir.Inspect(stateDir)
	if rep.Verdict != statedir.OK && rep.Verdict != statedir.Missing && rep.Verdict != statedir.DanglingSymlink {
		return false // not repairable here; the open below reports it in words
	}
	backupDir, snapshots, resetAt := startRestoreSources(cfg, stateDir)
	if backupDir == "" && len(snapshots) == 0 {
		return false // a first install: nothing anywhere says a database was here
	}
	now := time.Now()
	stamp := now.UTC().Format("20060102T150405Z")
	rec := recoveryRecord{
		DetectedAt: now, Cause: string(storehealth.CauseDatabaseMissing), Outcome: "not_recovered",
		Summary: "the database was missing when Observer started, and earlier copies of it exist",
	}
	step := func(format string, a ...any) { rec.Steps = append(rec.Steps, fmt.Sprintf(format, a...)) }
	switch rep.Verdict {
	case statedir.Missing:
		if merr := os.MkdirAll(stateDir, 0o700); merr != nil {
			return false
		}
		step("Created the state directory %s again.", stateDir)
	case statedir.DanglingSymlink:
		if merr := os.MkdirAll(rep.LinkTarget, 0o700); merr != nil {
			return false
		}
		step("Created %s again, the deleted target of the link %s.", rep.LinkTarget, rep.At)
	}
	rec.StateDirUsable = true
	if backupDir != "" {
		if restored, rerr := statebackup.Restore(backupDir, stateDir); rerr == nil && len(restored) > 0 {
			for _, r := range restored {
				rec.FilesRestored = append(rec.FilesRestored, r.Path)
			}
			step("Put back %d files from the copies in %s.", len(restored), backupDir)
		}
	}
	restoreDatabaseFromLadder(ctx, &rec, dbPath, backupDir, snapshots, resetAt)
	if !rec.DatabaseRestored {
		step("There is no usable full copy of the database, so Observer starts on a new, empty one. Earlier history is not in it.")
	}
	if len(rec.Steps) == 0 {
		return false
	}
	writeRecoveryRecord(rec, stateDir, backupDir, stamp, true)
	fmt.Fprintf(out, "WARN Observer's state in %s was missing at start. What it did:\n", stateDir)
	for _, s := range rec.Steps {
		fmt.Fprintf(out, "WARN   %s\n", s)
	}
	fmt.Fprintf(out, "WARN To start empty on purpose instead, run `observer uninstall --purge`, which removes the copies too.\n")
	return true
}

// restoreDatabaseFromFile writes a consistent copy of the database file
// src to dbPath, which must not exist. With stage, src and its write-ahead
// log are first copied beside dbPath and opened there: a filesystem
// snapshot is usually read-only, and a database in write-ahead mode cannot
// be opened in place on a read-only filesystem. A file that is not a
// database with tables in it is refused.
func restoreDatabaseFromFile(ctx context.Context, src, dbPath string, stage bool) error {
	if _, err := os.Lstat(dbPath); err == nil {
		return fmt.Errorf("%s already exists", dbPath)
	}
	open := src
	if stage {
		stageDir := dbPath + ".restore-stage"
		if err := os.MkdirAll(stageDir, 0o700); err != nil {
			return err
		}
		// The staging folder and what is in it are this function's own.
		defer func() { _ = os.RemoveAll(stageDir) }()
		open = filepath.Join(stageDir, "copy.db")
		if err := copyPrivateFile(src, open); err != nil {
			return err
		}
		if _, err := os.Stat(src + "-wal"); err == nil {
			if err := copyPrivateFile(src+"-wal", open+"-wal"); err != nil {
				return err
			}
		}
	}
	l, err := db.OpenLifeline(ctx, open)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	if n, terr := l.Tables(ctx); terr != nil || n == 0 {
		return fmt.Errorf("it is not a database with tables in it")
	}
	tmp := dbPath + ".restoring"
	if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := l.SnapshotInto(ctx, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, dbPath)
}

// copyPrivateFile copies src to dst, readable by this user only.
func copyPrivateFile(src, dst string) error {
	in, err := os.Open(src) //nolint:gosec // a path the caller chose to restore from
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // a path under Observer's own state directory
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// protectPurgeTargets returns, for `observer uninstall --purge`, the
// backup folders of this install and the state directory being reset. It
// is read before the state directory (and the settings in it) is removed.
func protectPurgeTargets() (backups []string, resetOf string) {
	cfg, err := config.Load(config.LoadOptions{})
	if err != nil {
		return nil, ""
	}
	return findBackupDirs(cfg), filepath.Dir(cfg.Observer.DBPath)
}

// finishProtectPurge removes the copies of a state directory the person
// reset on purpose and records the reset, so the next start does not
// restore what they removed.
func finishProtectPurge(out io.Writer, backups []string, resetOf string, dryRun bool) {
	purgeProtectBackups(out, backups, dryRun)
	if resetOf != "" && !dryRun {
		noteDeliberateReset(resetOf, time.Now())
	}
}

// purgeProtectBackups removes the backup directories after `observer
// uninstall --purge`: a reset the person asked for must not be undone by
// the next start. Only a directory that reads as Observer's backup (it
// holds a manifest or Observer's README) is removed.
func purgeProtectBackups(out io.Writer, dirs []string, dryRun bool) {
	for _, d := range dirs {
		if !regularFileAt(filepath.Join(d, "manifest.json")) && !regularFileAt(filepath.Join(d, "README.txt")) && !regularFileAt(filepath.Join(d, backupPointerName)) {
			continue
		}
		verb := "deleted"
		if dryRun {
			verb = "would delete"
		}
		fmt.Fprintf(out, "%-12s data %s %s (backup copies)\n", "observer", verb, d)
		if !dryRun {
			if err := os.RemoveAll(d); err != nil {
				fmt.Fprintf(out, "%-12s data ✗ remove %s: %v\n", "observer", d, err)
			}
		}
	}
}
