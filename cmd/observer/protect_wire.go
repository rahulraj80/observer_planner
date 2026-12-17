package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/db"
	"github.com/marmutapp/superbased-observer/internal/statebackup"
	"github.com/marmutapp/superbased-observer/internal/statedir"
	"github.com/marmutapp/superbased-observer/internal/storehealth"
)

// protect_wire.go: what the daemon does about its own state ([protect],
// owner's ruling 2026-12-14; incident
// notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md).
//
//   - protectBackupLoop keeps copies of the small critical files outside
//     the state directory (internal/statebackup).
//   - recoverStore runs once when the store becomes unavailable: it makes
//     the directory usable again, writes the database back through the
//     lifeline the daemon holds on it (internal/db.Lifeline), restores the
//     copied files and leaves a record of what happened and what it did.
//     The caller then restarts the daemon in place, so every part of the
//     process opens the restored database and the proxy's port keeps
//     answering.
//
// recoverStore never removes anything. A file it finds in the way is moved
// aside under a name that says so.

// protectBackupFirstDelay keeps the first pass off the start-up path.
const protectBackupFirstDelay = 2 * time.Minute

// recoveryRecordName is the record recoverStore leaves in the state
// directory, read by `observer doctor`.
const recoveryRecordName = "last-recovery.json"

// recoveryCooldown is how long after one recovery the daemon will not start
// another by itself. Two losses that close together mean something is
// deleting the directory repeatedly, and a person should look.
const recoveryCooldown = 10 * time.Minute

// protectBackupDir resolves where the copies of this state directory go:
// a folder named after the state directory (statebackup.SetName) under
// [protect] backup_dir, or under the per-user default. It refuses a
// location that would be deleted together with the state directory.
func protectBackupDir(cfg config.Config) (string, error) {
	stateDir := filepath.Dir(cfg.Observer.DBPath)
	root := cfg.Protect.BackupDir
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("protect: no home directory to keep backups under: %w", err)
		}
		root = statebackup.DefaultDir(runtime.GOOS, home, os.Getenv)
	}
	for _, pair := range [][2]string{{root, stateDir}, {resolvePath(root), resolvePath(stateDir)}} {
		if statebackup.Inside(pair[0], pair[1]) {
			return "", fmt.Errorf("protect: backup directory %s is inside the state directory %s and would be deleted with it; set [protect] backup_dir to a directory elsewhere", root, stateDir)
		}
	}
	return filepath.Join(root, statebackup.SetName(stateDir)), nil
}

// resolvePath follows symlinks as far as the path exists.
func resolvePath(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return p
}

// protectBackupLoop copies changed critical files every
// [protect] backup_every_hours. P1 like every sibling loop.
func protectBackupLoop(ctx context.Context, configPath string) {
	cfg, err := config.Load(config.LoadOptions{GlobalPath: configPath})
	if err != nil {
		return
	}
	logger := newLogger(cfg.Observer.LogLevel)
	dir, err := protectBackupDir(cfg)
	if err != nil {
		logger.Warn("protect: backups are off", "err", err)
		return
	}
	noteBackupLocation(filepath.Dir(cfg.Observer.DBPath), dir)
	every := time.Duration(cfg.Protect.BackupEveryHours) * time.Hour
	if every <= 0 {
		every = 6 * time.Hour
	}
	stateDir := filepath.Dir(cfg.Observer.DBPath)
	pass := func() {
		// A directory that is gone or half restored is not a source to
		// copy from: the copies are what will repair it.
		if captureParked() {
			return
		}
		res, rerr := statebackup.Run(stateDir, dir, statebackup.Options{})
		if rerr != nil {
			logger.Warn("protect: backup pass failed", "dir", dir, "err", rerr)
			return
		}
		if res.Copied > 0 {
			logger.Info("protect: backed up changed files", "files", res.Copied, "bytes", res.BytesWritten, "unchanged", res.Unchanged, "dir", dir)
		}
		if days := cfg.Protect.BackupDatabaseEveryDays; days > 0 {
			did, why, derr := backupDatabase(ctx, cfg.Observer.DBPath, dir, time.Duration(days)*24*time.Hour, time.Now(), statfsFreeBytes)
			switch {
			case derr != nil:
				logger.Warn("protect: database backup failed", "dir", dir, "err", derr)
			case did:
				logger.Info("protect: wrote a full copy of the database", "to", databaseBackupPath(dir))
			case why != "":
				logger.Debug("protect: database backup skipped", "why", why)
			}
		}
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(protectBackupFirstDelay):
	}
	pass()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pass()
		}
	}
}

// databaseBackupPath is where the one full copy of the database lives.
func databaseBackupPath(backupDir string) string {
	return filepath.Join(backupDir, "database", "observer.db")
}

// backupDatabase writes a full, consistent copy of the database to the
// backup directory when one is due. It reports whether it wrote, and when
// it did not, why. The previous copy is replaced only after the new one is
// complete.
func backupDatabase(ctx context.Context, dbPath, backupDir string, every time.Duration, now time.Time, freeBytes func(string) (uint64, error)) (bool, string, error) {
	dest := databaseBackupPath(backupDir)
	src, err := os.Stat(dbPath)
	if err != nil {
		return false, "the database is not at its path", nil
	}
	if last, lerr := os.Stat(dest); lerr == nil {
		if now.Sub(last.ModTime()) < every {
			return false, "the last copy is recent enough", nil
		}
		changed := src.ModTime().After(last.ModTime())
		if wal, werr := os.Stat(dbPath + "-wal"); werr == nil && wal.ModTime().After(last.ModTime()) {
			changed = true
		}
		if !changed {
			return false, "the database did not change since the last copy", nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return false, "", fmt.Errorf("protect.backupDatabase: %w", err)
	}
	// Room for the new copy beside the old one, and some to spare: a backup
	// must never be what fills the disk.
	if free, ferr := freeBytes(filepath.Dir(dest)); ferr == nil {
		if need := uint64(src.Size()) + uint64(src.Size())/4 + (1 << 30); free < need {
			return false, fmt.Sprintf("the backup disk has %d MB free and the copy needs %d MB", free>>20, need>>20), nil
		}
	}
	l, err := db.OpenLifeline(ctx, dbPath)
	if err != nil {
		return false, "", fmt.Errorf("protect.backupDatabase: %w", err)
	}
	defer func() { _ = l.Close() }()
	tmp := dest + ".new"
	if rerr := os.Remove(tmp); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return false, "", fmt.Errorf("protect.backupDatabase: %w", rerr)
	}
	if err := snapshotAsPlannedWrite(ctx, l, tmp); err != nil {
		return false, "", fmt.Errorf("protect.backupDatabase: %w", err)
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return false, "", fmt.Errorf("protect.backupDatabase: %w", err)
	}
	_ = os.Chtimes(dest, now, now)
	return true, "", nil
}

// recoveryRecord is what happened and what the daemon did about it.
type recoveryRecord struct {
	DetectedAt time.Time `json:"detected_at"`
	Cause      string    `json:"cause"`
	Summary    string    `json:"summary"`
	// Steps are the actions taken, in order, in plain sentences.
	Steps []string `json:"steps"`
	// DatabaseRestored: the database is back at its path.
	DatabaseRestored bool `json:"database_restored"`
	// DatabaseRescuedTo is where a copy of the database was written when it
	// could not be put back at its path.
	DatabaseRescuedTo string `json:"database_rescued_to,omitempty"`
	// FilesRestored are the copied files put back.
	FilesRestored []string `json:"files_restored,omitempty"`
	// StateDirUsable: the state directory can be written again.
	StateDirUsable bool `json:"state_dir_usable"`
	// Outcome is "restored", "rescued" (a copy exists, the directory could
	// not be repaired) or "not_recovered".
	Outcome string `json:"outcome"`
}

// recoverEnv is what recoverStore needs.
type recoverEnv struct {
	dbPath string
	// backupDir is "" when backups are off.
	backupDir string
	// recordDir is where the record is kept outside the state directory;
	// "" keeps none there.
	recordDir string
	// lifeline is nil when it could not be opened at start.
	lifeline *db.Lifeline
	snap     storehealth.Snapshot
	plan     storehealth.RecoveryPlan
	now      time.Time
}

// recoverStore repairs what it can and returns the record. It is safe to
// call when nothing can be done: the record then says so.
func recoverStore(ctx context.Context, env recoverEnv) recoveryRecord {
	rec := recoveryRecord{DetectedAt: env.snap.Since, Cause: string(env.snap.Cause), Summary: env.snap.Summary, Outcome: "not_recovered"}
	step := func(format string, a ...any) { rec.Steps = append(rec.Steps, fmt.Sprintf(format, a...)) }
	dir := filepath.Dir(env.dbPath)
	stamp := env.now.UTC().Format("20060102T150405Z")

	// 1. Make the directory usable again, by putting back exactly what was
	// there: the directory, or the deleted target of the link.
	usable := false
	switch rep := statedir.Inspect(dir); rep.Verdict {
	case statedir.OK:
		usable = true
	case statedir.Missing:
		if err := os.MkdirAll(dir, 0o700); err != nil {
			step("Could not create %s again: %v.", dir, err)
		} else {
			step("Created the state directory %s again.", dir)
			usable = true
		}
	case statedir.DanglingSymlink:
		if err := os.MkdirAll(rep.LinkTarget, 0o700); err != nil {
			step("Could not create %s, the deleted target of the link %s, again: %v.", rep.LinkTarget, rep.At, err)
		} else {
			step("Created %s again, the deleted target of the link %s.", rep.LinkTarget, rep.At)
			usable = statedir.Inspect(dir).Verdict == statedir.OK
		}
	default:
		step("The state directory cannot be repaired by the daemon: %s. %s", rep.Summary(), rep.Remedy())
	}

	// 2. The database, through the handle the daemon still holds on it.
	rescue := func(why string) {
		dest := env.dbPath + ".rescued-" + stamp
		if env.backupDir != "" {
			dest = filepath.Join(env.backupDir, "rescued", "observer-"+stamp+".db")
		} else if !usable {
			step("%s, and backups are off, so there is nowhere to write a copy of the database.", why)
			return
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			step("Could not create %s for a copy of the database: %v.", filepath.Dir(dest), err)
		} else if err := snapshotAsPlannedWrite(ctx, env.lifeline, dest); err != nil {
			step("Could not write a copy of the database: %v.", err)
		} else {
			rec.DatabaseRescuedTo = dest
			step("%s, so a full copy of the database the daemon was using is at %s.", why, dest)
		}
	}
	switch {
	case env.plan.DB == storehealth.DBNone || env.lifeline == nil:
		step("The daemon holds no handle on the old database, so it cannot write it back. Capture continues on a new database; what the old one held is not in it.")
	case env.plan.DB == storehealth.DBRescue:
		rescue("A full database was put at " + env.dbPath + " while the daemon ran and is kept")
	case usable:
		if err := restoreDatabaseAt(ctx, env.lifeline, env.dbPath, stamp, step); err != nil {
			step("Could not write the database back to %s: %v.", env.dbPath, err)
			rescue("The database could not be put back in place")
		} else {
			rec.DatabaseRestored = true
		}
	default:
		rescue("The state directory could not be repaired")
	}

	// 3. The small files, from the copies.
	if usable && env.backupDir != "" {
		restored, err := statebackup.Restore(env.backupDir, dir)
		for _, r := range restored {
			rec.FilesRestored = append(rec.FilesRestored, r.Path)
		}
		switch {
		case err != nil:
			step("Restoring the copied files stopped early: %v.", err)
		case len(restored) > 0:
			step("Put back %d files from the copies in %s.", len(restored), env.backupDir)
		}
	}

	rec.StateDirUsable = usable
	switch {
	case rec.DatabaseRestored:
		rec.Outcome = "restored"
	case rec.DatabaseRescuedTo != "":
		rec.Outcome = "rescued"
	}
	writeRecoveryRecord(rec, dir, env.recordDir, stamp, usable)
	return rec
}

// restoreDatabaseAt writes the database behind the lifeline to dbPath. A
// file already at dbPath (an empty database a later connection created, or
// one somebody put there) is moved aside, never overwritten or removed.
func restoreDatabaseAt(ctx context.Context, l *db.Lifeline, dbPath, stamp string, step func(string, ...any)) error {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		p := dbPath + suffix
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		aside := dbPath + ".displaced-" + stamp + suffix
		if err := os.Rename(p, aside); err != nil {
			return fmt.Errorf("move %s aside: %w", p, err)
		}
		step("Moved %s aside to %s: it is not the database this daemon was using.", p, aside)
	}
	tmp := dbPath + ".restoring"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := snapshotAsPlannedWrite(ctx, l, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, dbPath); err != nil {
		return err
	}
	step("Wrote the database back to %s from the handle the daemon still held on it.", dbPath)
	return nil
}

// writeRecoveryRecord saves rec where a person and `observer doctor` will
// find it. Best effort: a record that cannot be written is still logged by
// the caller.
func writeRecoveryRecord(rec recoveryRecord, stateDir, recordDir, stamp string, stateDirUsable bool) {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return
	}
	b = append(b, '\n')
	if stateDirUsable {
		_ = os.WriteFile(filepath.Join(stateDir, recoveryRecordName), b, 0o600)
	}
	if recordDir != "" {
		inc := filepath.Join(recordDir, "incidents")
		if os.MkdirAll(inc, 0o700) == nil {
			_ = os.WriteFile(filepath.Join(inc, stamp+".json"), b, 0o600)
		}
	}
}

// readRecoveryRecord returns the last record in stateDir, if there is one.
func readRecoveryRecord(stateDir string) (recoveryRecord, bool) {
	var rec recoveryRecord
	b, err := os.ReadFile(filepath.Join(stateDir, recoveryRecordName))
	if err != nil || json.Unmarshal(b, &rec) != nil {
		return rec, false
	}
	return rec, true
}

// recoveryAllowed reports whether the daemon may start a recovery by itself
// now: not when the last one was moments ago. The record in the state
// directory is deleted together with it, so the records kept in recordDir
// (outside the state directory) are consulted too.
func recoveryAllowed(stateDir, recordDir string, now time.Time) bool {
	recent := func(p string) bool {
		fi, err := os.Stat(p) //nolint:gosec // a recovery record under Observer's own state or backup directory
		return err == nil && now.Sub(fi.ModTime()) < recoveryCooldown
	}
	if recent(filepath.Join(stateDir, recoveryRecordName)) {
		return false
	}
	if recordDir != "" {
		incidents, _ := filepath.Glob(filepath.Join(recordDir, "incidents", "*.json"))
		for _, p := range incidents {
			if recent(p) {
				return false
			}
		}
	}
	return true
}

// recoveryRecordDir is where records of recoveries are kept outside the
// state directory: the backup directory, whether or not copies are on. A
// record says what happened; it holds none of the state's content.
func recoveryRecordDir(cfg config.Config) string {
	d, err := protectBackupDir(cfg)
	if err != nil {
		return ""
	}
	return d
}

// logRecovery writes the record to the log, one line per step.
func logRecovery(logger *slog.Logger, rec recoveryRecord) {
	for _, s := range rec.Steps {
		logger.Warn("store recovery: " + s)
	}
	switch {
	case rec.Outcome == "restored":
		logger.Warn("store recovery: the database is back in place")
	case rec.Outcome == "rescued":
		logger.Warn("store recovery: a copy of the database the daemon was using is safe at " + rec.DatabaseRescuedTo)
	case rec.StateDirUsable:
		logger.Error("store recovery: the old database could not be recovered; capture continues on a new one")
	}
	if !rec.StateDirUsable {
		logger.Error("store recovery: the state directory could not be repaired, so capture stays paused until a person repairs it and restarts Observer. The proxy keeps forwarding.", "fault", rec.Summary)
	}
}

// storeRecoveryLiveTerminals reports how many dashboard terminals are live,
// set by `observer start` once the terminal stack exists. An in-place
// restart ends them, so an automatic one waits for zero.
var storeRecoveryLiveTerminals atomic.Pointer[func() int]

// liveTerminalsNow is the count, zero when no terminal stack is running.
func liveTerminalsNow() int {
	if f := storeRecoveryLiveTerminals.Load(); f != nil {
		return (*f)()
	}
	return 0
}

// storeRecoverer is the store-health loop's recovery state: one attempt per
// distinct cause, then an in-place restart once no dashboard terminal is
// live.
type storeRecoverer struct {
	cfg      config.Config
	logger   *slog.Logger
	lifeline *db.Lifeline
	// restart restarts the daemon in place; nil means it cannot.
	restart func() error

	tried          map[storehealth.Cause]bool
	restartPending bool
	waitLogged     bool
}

// onProbe runs after every probe.
func (r *storeRecoverer) onProbe(ctx context.Context, snap storehealth.Snapshot) {
	if r.restartPending {
		r.tryRestart()
		return
	}
	if snap.State != storehealth.Unavailable || r.tried[snap.Cause] {
		return
	}
	if r.tried == nil {
		r.tried = map[storehealth.Cause]bool{}
	}
	r.tried[snap.Cause] = true
	dbPath := r.cfg.Observer.DBPath
	now := time.Now()
	recordDir := recoveryRecordDir(r.cfg)
	if !recoveryAllowed(filepath.Dir(dbPath), recordDir, now) {
		r.logger.Error("store recovery: the store was lost again within " + recoveryCooldown.String() + " of the last recovery, so the daemon will not repair it by itself a second time. Something is deleting " + filepath.Dir(dbPath) + " repeatedly; find it, then restart Observer. The proxy keeps forwarding.")
		return
	}
	facts := storehealth.RecoveryFacts{Cause: snap.Cause, HasLifeline: r.lifeline != nil}
	if fi, err := os.Stat(dbPath); err == nil {
		facts.PathBytes = fi.Size()
	}
	if r.lifeline != nil {
		facts.HeldBytes, _ = r.lifeline.Bytes(ctx)
	}
	plan := storehealth.PlanRecovery(facts)
	if !plan.Act {
		return
	}
	backupDir := ""
	if r.cfg.Protect.Backup {
		if d, err := protectBackupDir(r.cfg); err == nil {
			backupDir = d
		}
	}
	r.logger.Warn("store recovery: starting. " + plan.Why)
	rec := recoverStore(ctx, recoverEnv{dbPath: dbPath, backupDir: backupDir, recordDir: recordDir, lifeline: r.lifeline, snap: snap, plan: plan, now: now})
	logRecovery(r.logger, rec)
	if plan.Restart && rec.StateDirUsable {
		r.restartPending = true
		r.tryRestart()
	}
}

// tryRestart restarts the daemon in place when nothing would be ended by it.
func (r *storeRecoverer) tryRestart() {
	if n := liveTerminalsNow(); n > 0 {
		if !r.waitLogged {
			r.waitLogged = true
			r.logger.Warn("store recovery: the daemon must restart in place to use the database now at its path, and a restart would end the dashboard terminals that are open. It waits for them to end; capture stays paused until then, the proxy keeps forwarding. `observer service restart` restarts it now.", "open_terminals", n)
		}
		return
	}
	r.restartPending = false
	if r.restart == nil {
		r.logger.Error("store recovery: this daemon cannot restart itself in place; restart Observer to resume capture")
		return
	}
	r.logger.Warn("store recovery: restarting the daemon in place; the proxy port keeps answering")
	if err := r.restart(); err != nil {
		r.logger.Error("store recovery: the in-place restart was refused; restart Observer to resume capture", "err", err)
	}
}
