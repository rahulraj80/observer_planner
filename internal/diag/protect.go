package diag

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/statebackup"
)

// protect.go: the doctor rows for [protect], Observer looking after its own
// state and its own use of the machine
// (notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md). Each row
// reads a small file the daemon writes; none starts or changes anything.

// recoveryShownFor is how long a past recovery stays a warning.
const recoveryShownFor = 7 * 24 * time.Hour

func stateDirOf(cfg config.Config, homeDir string) string {
	path := cfg.Observer.DBPath
	if strings.HasPrefix(path, "~/") && homeDir != "" {
		path = filepath.Join(homeDir, path[2:])
	}
	return filepath.Dir(path)
}

// checkProtectRecovery reports the last time the daemon had to repair its
// own store, with what it did.
func checkProtectRecovery(cfg config.Config, homeDir string, now time.Time) Check {
	const name = "protect.recovery"
	var rec struct {
		DetectedAt time.Time `json:"detected_at"`
		Summary    string    `json:"summary"`
		Steps      []string  `json:"steps"`
		Outcome    string    `json:"outcome"`
	}
	path := filepath.Join(stateDirOf(cfg, homeDir), "last-recovery.json")
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &rec) != nil {
		if !cfg.Protect.Monitor || !cfg.Protect.Recover {
			return Check{Name: name, Status: StatusOK, Message: "off by choice ([protect] monitor / recover): the daemon reports a lost database but does not repair it"}
		}
		return Check{Name: name, Status: StatusOK, Message: "the daemon has not had to repair its store"}
	}
	msg := fmt.Sprintf("on %s Observer's store was lost while the daemon ran (%s); outcome: %s", rec.DetectedAt.UTC().Format("2006-01-02 15:04 UTC"), rec.Summary, rec.Outcome)
	details := append([]string{}, rec.Steps...)
	details = append(details, "Find what deleted it before it happens again. The record is "+path+"; delete that file to clear this row.")
	status := StatusWarn
	if now.Sub(rec.DetectedAt) > recoveryShownFor && rec.Outcome == "restored" {
		status = StatusOK
	}
	return Check{Name: name, Status: status, Message: msg, Details: details}
}

// checkProtectFootprint reports what the daemon last concluded about its
// own CPU, memory and disk use.
func checkProtectFootprint(cfg config.Config, homeDir string) Check {
	const name = "protect.footprint"
	if !cfg.Protect.Monitor {
		return Check{Name: name, Status: StatusOK, Message: "off by choice ([protect] monitor = false): the daemon does not watch its own CPU, memory and disk use"}
	}
	var st struct {
		At        time.Time `json:"at"`
		Level     string    `json:"level"`
		Acting    bool      `json:"acting"`
		Findings  []string  `json:"findings"`
		Diagnosis string    `json:"diagnosis"`
		Evidence  string    `json:"diagnosis_files_in"`
		HeldBack  string    `json:"restart_held_back_why"`
	}
	b, err := os.ReadFile(filepath.Join(stateDirOf(cfg, homeDir), "footprint.json"))
	if err != nil || json.Unmarshal(b, &st) != nil || st.Level == "normal" {
		return Check{Name: name, Status: StatusOK, Message: fmt.Sprintf("within limits (CPU %d%% of one core, memory %d MB, %d MB written an hour)", cfg.Protect.CPUPercentLimit, cfg.Protect.MemoryMBLimit, cfg.Protect.DiskWriteMBPerHourLimit)}
	}
	var details []string
	details = append(details, st.Findings...)
	if st.Diagnosis != "" {
		details = append(details, "Where it was working: "+st.Diagnosis)
	}
	if st.Evidence != "" {
		details = append(details, "Evidence for a bug report: "+st.Evidence)
	}
	if st.HeldBack != "" {
		details = append(details, "A restart was held back: "+st.HeldBack)
	}
	if !st.Acting {
		details = append(details, "[protect] arrest is off, so the daemon only reports.")
	}
	meaning := map[string]string{
		"polite":    "the daemon limits itself to one CPU core",
		"safe_mode": "capture and backups are stopped; the proxy and the dashboard keep running",
		"restart":   "memory stayed over its limit with everything stopped",
	}[st.Level]
	status := StatusWarn
	if st.Level != "polite" {
		status = StatusFail
	}
	return Check{Name: name, Status: status, Message: fmt.Sprintf("since %s Observer is over its own limits: %s", st.At.UTC().Format("2006-01-02 15:04 UTC"), meaning), Details: details}
}

// checkProtectBackup reports on the copies of the critical files.
func checkProtectBackup(cfg config.Config, homeDir string, now time.Time) Check {
	const name = "protect.backup"
	if !cfg.Protect.Backup {
		return Check{Name: name, Status: StatusOK, Message: "off by choice ([protect] backup = false): settings, keys and policy files in the state directory are not copied anywhere"}
	}
	root := cfg.Protect.BackupDir
	if root == "" {
		root = statebackup.DefaultDir(runtime.GOOS, homeDir, os.Getenv)
	}
	if statebackup.Inside(root, stateDirOf(cfg, homeDir)) {
		return Check{
			Name: name, Status: StatusFail, Message: "the backup directory " + root + " is inside the state directory and would be deleted with it",
			Details: []string{"Set [protect] backup_dir to a directory elsewhere, or remove the key to use the default."},
		}
	}
	dir := filepath.Join(root, statebackup.SetName(stateDirOf(cfg, homeDir)))
	m, err := statebackup.ReadManifest(dir)
	if err != nil {
		return Check{Name: name, Status: StatusWarn, Message: "the backup record in " + dir + " cannot be read", Details: []string{err.Error()}}
	}
	if len(m.Files) == 0 {
		return Check{Name: name, Status: StatusOK, Message: "no copies yet in " + dir + "; the daemon makes the first a few minutes after it starts"}
	}
	msg := fmt.Sprintf("%d files copied to %s, last change %s", len(m.Files), dir, m.UpdatedAt.UTC().Format("2006-01-02 15:04 UTC"))
	var details []string
	if fi, serr := os.Stat(filepath.Join(dir, "database", "observer.db")); serr == nil {
		details = append(details, fmt.Sprintf("Full database copy: %d MB, written %s.", fi.Size()>>20, fi.ModTime().UTC().Format("2006-01-02 15:04 UTC")))
	} else if cfg.Protect.BackupDatabaseEveryDays > 0 {
		details = append(details, "No full database copy yet.")
	} else {
		details = append(details, "Full database copies are off (backup_database_every_days = 0).")
	}
	_ = now
	return Check{Name: name, Status: StatusOK, Message: msg, Details: details}
}

// ProtectAlerts returns one line for each thing the daemon's
// self-protection wants a person to know now: a store it had to repair, a
// footprint over its limits, a backup that cannot work. Empty when all is
// well. It reads the same small files the doctor rows read and never opens
// the database, so it answers when the database is the thing that is lost.
func ProtectAlerts(cfg config.Config, homeDir string, now time.Time) []string {
	var out []string
	for _, c := range []Check{
		checkStateDir(cfg, homeDir),
		checkProtectRecovery(cfg, homeDir, now),
		checkProtectFootprint(cfg, homeDir),
		checkProtectBackup(cfg, homeDir, now),
	} {
		if c.Status == StatusOK {
			continue
		}
		out = append(out, fmt.Sprintf("%s: %s", strings.ToUpper(c.Status.String()), c.Message))
	}
	return out
}
